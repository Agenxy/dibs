// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

type claudeColdTestProber struct {
	boot, liveStart time.Time
}

func (p claudeColdTestProber) BootTime() time.Time { return p.boot }
func (p claudeColdTestProber) Alive(pid int) bool  { return pid == 22222 }
func (p claudeColdTestProber) StartMillis(pid int) (int64, bool) {
	return p.liveStart.UnixMilli(), p.Alive(pid)
}

func TestClaudeDesktopColdAtBootWithAcceptedWorkAndUnreadMail(t *testing.T) {
	testClaudeDesktopColdAtBoot(t, false, false)
}

func TestClaudeDesktopColdAtBootWithFullHumanMailbox(t *testing.T) {
	testClaudeDesktopColdAtBoot(t, true, false)
}

func TestClaudeDesktopColdSendKeepsOneContactPerOutage(t *testing.T) {
	testClaudeDesktopColdAtBoot(t, false, true)
}

func testClaudeDesktopColdAtBoot(t *testing.T, fullHuman, newAsks bool) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := filepath.Join(home, "Library", "Application Support", "Claude", "claude-code-sessions", "account", "org")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	boot := time.Now().Add(-time.Minute).Truncate(time.Second)
	beforeBoot := boot.Add(-time.Minute)
	limits := core.DefaultLimits()
	if fullHuman {
		limits.MaxMailboxDepth = 1
	}
	st := core.NewState("cold-contact", limits)
	ledger := &memLedger{}
	apply := func(op *core.Op) core.Result {
		t.Helper()
		r, events, err := st.Apply(op, beforeBoot)
		if err != nil {
			t.Fatalf("setup %s: %v", op.Kind, err)
		}
		if events != nil {
			ledger.ops = append(ledger.ops, op)
		}
		return r
	}
	apply(&core.Op{Kind: core.OpRegister, Name: "person", Nonce: humanNonce(), NewToken: "person"})
	sender := &core.Op{Kind: core.OpRegister, Name: "sender", NewToken: "sender"}
	if newAsks {
		sender.Agent = &core.AgentInfo{Surface: harnessenv.ClaudeDesktop}
	}
	apply(sender)
	apply(&core.Op{Kind: core.OpAckBoard, Token: "sender"})
	apply(&core.Op{Kind: core.OpRegister, Name: "coordinator", NewToken: "coordinator"})
	apply(&core.Op{Kind: core.OpGrantRole, To: "coordinator", Mode: core.RoleCoordinator})
	if fullHuman {
		apply(&core.Op{Kind: core.OpSendMessage, Token: "sender", To: "person", MsgType: core.MsgQuestion, Body: "private owner question"})
	}
	for _, seat := range []struct {
		id, cli, app string
		host         string
		pid          int
		start        time.Time
	}{
		{"lead", "6336088d-1111-4222-8333-444455556666", "local_08697f65-6786-4c61-96f8-9af1aa07b24e", "", 12345, beforeBoot},
		{"worker", "6336088d-1111-4222-8333-444455557777", "local_08697f65-6786-4c61-96f8-9af1aa07b24f", "", 12346, beforeBoot},
		{"running-seat", "6336088d-1111-4222-8333-444455558888", "local_08697f65-6786-4c61-96f8-9af1aa07b240", "", 22222, boot},
		{"remote-seat", "6336088d-1111-4222-8333-444455559999", "local_08697f65-6786-4c61-96f8-9af1aa07b241", "remote-host", 12347, beforeBoot},
	} {
		body, err := json.Marshal(map[string]string{"sessionId": seat.app, "cliSessionId": seat.cli})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, seat.app+".json"), body, 0o600); err != nil {
			t.Fatal(err)
		}
		info := &core.AgentInfo{Surface: harnessenv.ClaudeDesktop, Harness: "Claude Code", HostID: seat.host}
		if seat.id == "lead" || seat.id == "worker" {
			info.Project, info.RepoRemote = "Fixture project", "example.invalid/fixture-project"
		}
		apply(&core.Op{
			Kind: core.OpRegister, Name: seat.id, Nonce: "reboot-fixture-" + seat.id, NewToken: seat.id, AgentKind: core.KindPersistent,
			SessionID: seat.cli, PID: seat.pid, ProcStart: seat.start.UnixMilli(),
			Agent: info,
		})
		apply(&core.Op{Kind: core.OpAckBoard, Token: seat.id})
	}
	ask := apply(&core.Op{Kind: core.OpSendMessage, Token: "sender", To: "lead", MsgType: core.MsgRequest, Body: "private accepted work"})
	serial := ask["msg_serial"].(uint64)
	apply(&core.Op{Kind: core.OpRespond, Token: "lead", MsgSerial: serial, Disposition: "approve"})
	for _, recipient := range []string{"worker", "running-seat", "remote-seat"} {
		apply(&core.Op{Kind: core.OpSendMessage, Token: "sender", To: recipient, MsgType: core.MsgNotify, Body: "private unread FYI"})
	}
	if !st.Messages[serial].Owed(beforeBoot) || len(st.Inbox("worker")) != 1 {
		t.Fatal("setup: fixture lost its obligations")
	}

	seeded := len(ledger.ops)
	prober := claudeColdTestProber{boot: boot, liveStart: boot}
	e := New(st, ledger, prober)
	e.SetHumanNotifier(noContactDesktop{})
	feed, detach, relayAttachErr := e.AttachHumanRelay()
	if relayAttachErr != nil {
		t.Fatal(relayAttachErr)
	}
	defer detach()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go e.Run(ctx)
	defer func() { cancel(); <-e.Done() }()

	board, err := e.Board(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(board["claude_cold_contact"])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"lead", "worker", boot.UTC().Format(time.RFC3339), "claude://code/continue?session="} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("startup cold-seat contact is missing %q: %s", want, raw)
		}
	}
	if strings.Contains(string(raw), "private ") {
		t.Fatalf("contact leaked private mail: %s", raw)
	}
	if strings.Contains(string(raw), "running-seat") || strings.Contains(string(raw), "remote-seat") {
		t.Fatalf("contact claimed a running or remote seat was cold: %s", raw)
	}
	select {
	case notice := <-feed:
		if !strings.Contains(notice.Body, "2 Claude Desktop seats cold") {
			t.Fatalf("expected one grouped human contact, got %+v", notice)
		}
	case <-ctx.Done():
		t.Fatal("startup produced no grouped human contact")
	}
	if fullHuman {
		return
	}

	// Neither reconnect nor a separate human delivery repeats the contact.
	pending, err := e.PendingForHuman(ctx)
	if err != nil || len(pending) != 0 || len(feed) != 0 {
		t.Fatalf("relay reconnect repeated the contact: %v %v", pending, err)
	}
	sendHuman := func(body string) {
		t.Helper()
		if _, err := e.Do(ctx, &core.Op{Kind: core.OpSendMessage, Token: "sender", To: "person", MsgType: core.MsgNotify, Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	sendHuman("first ordinary human delivery")
	if len(feed) != 1 || (<-feed).Body != "first ordinary human delivery" {
		t.Fatal("ordinary human delivery repeated the grouped contact")
	}
	sendHuman("second ordinary human delivery")
	if len(feed) != 1 || (<-feed).Body != "second ordinary human delivery" {
		t.Fatal("the unresolved contact sent a second reminder")
	}
	if newAsks {
		const alert = "Claude Desktop contact alert"
		if got := readContactUpdates(t, e, ctx, "coordinator", "inbox"); !strings.Contains(got, alert) {
			t.Errorf("coordinator missed the grouped alert: %s", got)
		}
		assertColdAskNotices(t, e, ctx, feed)
		if got := readContactUpdates(t, e, ctx, "coordinator", "inbox"); strings.Contains(got, alert) {
			t.Errorf("unchanged outage re-alerted the coordinator: %s", got)
		}
		assertColdContactRearmsAfterReach(t, e, ctx, feed)
		return
	}

	if _, err := e.Do(ctx, &core.Op{Kind: core.OpRespond, Token: "lead", MsgSerial: serial, Disposition: "done", Body: "fixture delivered"}); err != nil {
		t.Fatal(err)
	}
	board, err = e.Board(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(board["claude_cold_contact"])
	if err != nil || strings.Contains(string(raw), "lead") || !strings.Contains(string(raw), "worker") {
		t.Fatalf("acted-on seat kept the contact open: %s / %v", raw, err)
	}
	cancel()
	<-e.Done()

	replayed := core.NewState("cold-contact", core.DefaultLimits())
	for i, op := range ledger.ops {
		at := beforeBoot
		if i >= seeded {
			at = boot.Add(time.Minute)
		}
		if _, _, err := replayed.Apply(op, at); err != nil {
			t.Fatalf("replay %s: %v", op.Kind, err)
		}
	}
	if replayed.Serial != st.Serial || replayed.ColdClaudeContact == nil ||
		len(replayed.ColdClaudeContact.Notices) != 1 {
		t.Fatal("the ledger lost the unresolved group or its posting receipt")
	}
	restarted := New(replayed, &memLedger{}, prober)
	restarted.SetHumanNotifier(noContactDesktop{})
	restartFeed, detachRestart, relayAttachErr := restarted.AttachHumanRelay()
	if relayAttachErr != nil {
		t.Fatal(relayAttachErr)
	}
	defer detachRestart()
	restartCtx, stopRestart := context.WithTimeout(context.Background(), 5*time.Second)
	defer func() { stopRestart(); <-restarted.Done() }()
	go restarted.Run(restartCtx)
	b, err := restarted.Board(restartCtx)
	if err != nil || b["claude_cold_contact"] == nil || len(restartFeed) != 0 {
		t.Fatalf("restart dropped or repeated the grouped contact: %v / %v", b["claude_cold_contact"], err)
	}
}

func assertColdAskNotices(t *testing.T, e *Engine, ctx context.Context, feed <-chan HumanNotice) {
	t.Helper()
	send := func(kind, id string) core.Result {
		t.Helper()
		r, err := e.Do(ctx, &core.Op{
			Kind: core.OpSendMessage, Token: "sender", To: "worker", MsgType: kind,
			OpID: id, Body: "PRIVATE-COLD-ASK",
		})
		if err != nil || r["ok"] != true {
			t.Fatalf("send %s: %v / %v", kind, r, err)
		}
		return r
	}
	for _, kind := range []string{core.MsgQuestion, core.MsgRequest} {
		r := send(kind, kind)
		raw, err := json.Marshal(r["delivery"])
		if err != nil || !strings.Contains(string(raw), `"woken":false`) ||
			!strings.Contains(string(raw), "claude_desktop_no_background_route") ||
			!strings.Contains(string(raw), "Fixture project") {
			t.Errorf("%s omitted the structured failure and project: %s / %v", kind, raw, err)
		}
		if note, _ := r["note"].(string); !strings.Contains(note, "Fixture project") {
			t.Errorf("%s omitted the project from the delivery note: %q", kind, note)
		}
		delivery, _ := r["delivery"].(core.Result)
		relay, _ := delivery["relay"].(core.Result)
		serial, _ := r["msg_serial"].(uint64)
		want := fmt.Sprintf("Dibs: new %s from sender, message #%d.", kind, serial)
		if relay["session"] != "local_08697f65-6786-4c61-96f8-9af1aa07b24f" || relay["notice"] != want || len(relay) != 2 {
			t.Errorf("%s relay should contain only the app session and factual notice: %v", kind, relay)
		}
		if len(feed) != 0 {
			t.Errorf("%s repeated the grouped alert during the same outage", kind)
			<-feed
		}
		retry := send(kind, kind)
		retryDelivery, _ := retry["delivery"].(core.Result)
		if retry["deduplicated"] != true || retryDelivery["relay"] != nil {
			t.Fatalf("same op ID must not offer a second relay: %v", retry)
		}
		if len(feed) != 0 {
			t.Fatal("a retry posted another grouped alert")
		}
	}
	send(core.MsgNotify, "fyi")
	if len(feed) != 0 {
		t.Fatal("an FYI re-posted the grouped alert")
	}
	joined, err := e.Do(ctx, &core.Op{
		Kind: core.OpUpdate, Token: "running-seat",
		Agent: &core.AgentInfo{CWD: t.TempDir(), Project: "Fixture project", RepoRemote: "example.invalid/fixture-project"},
	})
	if err != nil || joined["ok"] != true {
		t.Fatalf("setup: running seat could not join the checkout: %v / %v", joined, err)
	}
	r := send(core.MsgQuestion, "ask-with-running-seat")
	delivery, _ := r["delivery"].(core.Result)
	if delivery["unreachable_projects"] != nil {
		t.Errorf("project reported unreachable with a running seat: %v", delivery)
	}
	if len(feed) != 0 {
		t.Error("another ask repeated the grouped alert")
	}
}

func assertColdContactRearmsAfterReach(t *testing.T, e *Engine, ctx context.Context, feed <-chan HumanNotice) {
	t.Helper()
	var oldSerial uint64
	var worker core.ClaudeColdSeat
	onLoop(t, ctx, e, func(st *core.State) {
		c := st.ColdClaudeContact
		oldSerial = c.Serial
		for _, seat := range c.Seats {
			if seat.Agent == "worker" {
				worker = seat
			}
		}
		e.applyColdClaude(nil, time.Now())
		if st.ColdClaudeContact == nil || st.ColdClaudeContact.Serial != oldSerial {
			t.Error("an empty probe ended the outage without observing recovery")
		}
	})
	if worker.Agent == "" {
		t.Fatal("setup: original worker binding is missing")
	}
	for _, token := range []string{"lead", "worker"} {
		if _, err := e.Inbox(ctx, token); err != nil {
			t.Fatal(err)
		}
	}
	onLoop(t, ctx, e, func(st *core.State) {
		if st.ColdClaudeContact != nil {
			t.Error("positive contact did not end both outages")
		}
		// Keep the latest work in the worker's mailbox and record a later
		// cold observation of the same binding.
		if _, err := e.applyAndLedger(&core.Op{
			Kind: core.OpSendMessage, Token: "sender", To: "worker", MsgType: core.MsgRequest,
			Body: "new work after confirmed recovery",
		}, time.Now()); err != nil {
			t.Error(err)
			return
		}
		now := time.Now()
		e.applyColdClaude([]claudeColdCandidate{{ClaudeColdSeat: worker, checkedAt: now}}, now)
		if c := st.ColdClaudeContact; c == nil || c.Serial == oldSerial {
			t.Errorf("new outage did not get its own alert: %+v", c)
		}
	})
	select {
	case n := <-feed:
		if !strings.Contains(n.Body, "1 Claude Desktop seats cold") {
			t.Errorf("wrong new outage alert: %q", n.Body)
		}
	default:
		t.Error("new outage did not alert the person")
	}
	if got := readContactUpdates(t, e, ctx, "coordinator", "inbox"); !strings.Contains(got, "Claude Desktop contact alert") {
		t.Errorf("new outage did not alert the coordinator: %s", got)
	}
}
