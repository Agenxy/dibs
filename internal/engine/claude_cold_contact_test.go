// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"encoding/json"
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
	testClaudeDesktopColdAtBoot(t, false)
}

func TestClaudeDesktopColdAtBootWithFullHumanMailbox(t *testing.T) {
	testClaudeDesktopColdAtBoot(t, true)
}

func testClaudeDesktopColdAtBoot(t *testing.T, fullHuman bool) {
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
	apply(&core.Op{Kind: core.OpRegister, Name: "sender", NewToken: "sender"})
	apply(&core.Op{Kind: core.OpAckBoard, Token: "sender"})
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
		apply(&core.Op{
			Kind: core.OpRegister, Name: seat.id, Nonce: "reboot-fixture-" + seat.id, NewToken: seat.id, AgentKind: core.KindPersistent,
			SessionID: seat.cli, PID: seat.pid, ProcStart: seat.start.UnixMilli(),
			Agent: &core.AgentInfo{Surface: harnessenv.ClaudeDesktop, Harness: "Claude Code", HostID: seat.host},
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
	feed, detach := e.AttachHumanRelay()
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

	// Merely reopening the relay must not replay a posted FYI, or use up
	// the reminder without an ordinary human delivery to accompany it.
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
	if len(feed) != 2 || (<-feed).Body != "first ordinary human delivery" ||
		!strings.Contains((<-feed).Body, "2 Claude Desktop seats cold") {
		t.Fatal("the next human delivery did not carry a single reminder")
	}
	sendHuman("second ordinary human delivery")
	if len(feed) != 1 || (<-feed).Body != "second ordinary human delivery" {
		t.Fatal("the unresolved contact sent a second reminder")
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
		len(replayed.ColdClaudeContact.Notices) != 2 {
		t.Fatal("the ledger lost the unresolved group or its reminder budget")
	}
	restarted := New(replayed, &memLedger{}, prober)
	restarted.SetHumanNotifier(noContactDesktop{})
	restartFeed, detachRestart := restarted.AttachHumanRelay()
	defer detachRestart()
	restartCtx, stopRestart := context.WithTimeout(context.Background(), 5*time.Second)
	defer func() { stopRestart(); <-restarted.Done() }()
	go restarted.Run(restartCtx)
	b, err := restarted.Board(restartCtx)
	if err != nil || b["claude_cold_contact"] == nil || len(restartFeed) != 0 {
		t.Fatalf("restart dropped or repeated the grouped contact: %v / %v", b["claude_cold_contact"], err)
	}
}
