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

const (
	relayFixtureApp    = "local_fixture-target"
	relayFixtureThread = "a91c550b-23ef-49aa-8d0e-17182a7a4484"
)

func TestClaudeDesktopRelayThroughSend(t *testing.T) {
	e, ctx, sender, relay, target := claudeRelayFixture(t)
	send := func(kind, id string) core.Result {
		t.Helper()
		res, err := e.Do(ctx, &core.Op{
			Kind: core.OpSendMessage, Token: sender, To: "target", MsgType: kind,
			Body: "PRIVATE-SOURCE-MAIL", OpID: id,
		})
		if err != nil || res["ok"] != true {
			t.Fatalf("send %s: %v / %v", kind, res, err)
		}
		delivery, _ := res["delivery"].(core.Result)
		if delivery["woken"] != false || delivery["reason"] != "claude_desktop_no_background_route" {
			t.Fatalf("setup: target was not diagnosed as closed: %v", res)
		}
		return res
	}
	inbox := func() []core.Result {
		t.Helper()
		result, err := e.Inbox(ctx, relay)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(result["inbox"])
		if err != nil {
			t.Fatal(err)
		}
		var messages []core.Result
		if err := json.Unmarshal(raw, &messages); err != nil {
			t.Fatal(err)
		}
		return messages
	}
	fyi := send(core.MsgNotify, "fyi")
	if fyi["delivery"].(core.Result)["relay_agent"] != nil || len(inbox()) != 0 {
		t.Fatal("FYI reached the relay")
	}
	first := send(core.MsgQuestion, "first")
	diagnostic, err := e.DiagnoseWake(ctx, sender, "target")
	if err != nil || diagnostic["relay_agent"] != "relay" || diagnostic["relay_active"] != true ||
		diagnostic["relay_source_serial"] != first["msg_serial"] {
		t.Fatalf("diagnose_wake did not identify the relay: %v / %v", diagnostic, err)
	}
	if _, err := e.ReadMail(ctx, relay, first["msg_serial"].(uint64), true); err == nil {
		t.Fatal("relay obtained access to the source ask")
	}
	// The wake shows the whole notice, which consumes it. The session has to be
	// in the same text, or the relay learns of mail it has nowhere to pass on.
	digest, err := e.FreshWakeDigestFor(ctx, relay, "relay-thread")
	if err != nil || !strings.Contains(digest, "claude_relay_session "+relayFixtureApp) {
		t.Fatalf("the relay's wake does not name the target session: %q / %v", digest, err)
	}
	if delivery := first["delivery"].(core.Result); delivery["relay_agent"] != "relay" || delivery["relay"] != nil {
		t.Fatalf("send did not assign the opted-in relay: %v", delivery)
	}
	if r := send(core.MsgRequest, "second"); r["delivery"].(core.Result)["relay_agent"] != "relay" {
		t.Fatalf("active relay missing from coalesced send: %v", r)
	}
	send(core.MsgQuestion, "first")
	check := func(source uint64) {
		t.Helper()
		mails := inbox()
		want := fmt.Sprintf("Dibs: new question from sender, message #%d.", source)
		if len(mails) != 1 || mails[0]["type"] != core.MsgNotify ||
			mails[0]["claude_relay_session"] != relayFixtureApp || mails[0]["body"] != want {
			t.Fatalf("relay mailbox: %v", mails)
		}
		if strings.Contains(fmt.Sprint(mails), "PRIVATE-SOURCE-MAIL") {
			t.Fatal("relay saw source mail")
		}
		serial := uint64(mails[0]["serial"].(float64))
		if _, err := e.Do(ctx, &core.Op{Kind: core.OpAckMessage, Token: relay, MsgSerial: serial}); err != nil {
			t.Fatal(err)
		}
	}
	check(first["msg_serial"].(uint64))
	if _, err := e.ReadMail(ctx, target, first["msg_serial"].(uint64), true); err != nil {
		t.Fatal(err)
	}
	markClaudeRelayTargetClosed(t, e, ctx)
	next := send(core.MsgQuestion, "new-episode")
	if _, err := e.HookPoll(ctx, relayFixtureThread, "UserPromptSubmit", "", false, false); err != nil {
		t.Fatalf("target turn start: %v", err)
	}
	mails := inbox()
	if len(mails) != 1 || mails[0]["claude_relay_session"] != nil {
		t.Fatalf("target turn start left a usable stale relay instruction: %v", mails)
	}
	if digest, err := e.FreshWakeDigestFor(ctx, relay, "relay-thread"); err != nil ||
		strings.Contains(digest, relayFixtureApp) {
		t.Fatalf("a closed relay episode still names its session: %q / %v", digest, err)
	}
	if serial, ok := mails[0]["serial"].(float64); !ok ||
		uint64(serial) <= next["msg_serial"].(uint64) {
		t.Fatal("setup: expected the second episode's notice")
	}
	markClaudeRelayTargetClosed(t, e, ctx)
	third := send(core.MsgQuestion, "new-after-turn")
	if delivery := third["delivery"].(core.Result); delivery["relay_source_serial"] != third["msg_serial"] {
		t.Fatalf("observed turn did not close the relay episode: %v", delivery)
	}
	folded := replayed(t, ctx, e, e.led.(*memLedger))
	episode := folded.ActiveClaudeRelay(folded.Agents["target"])
	if episode == nil || episode.SourceSerial != third["msg_serial"] ||
		folded.Messages[episode.NoticeSerial].ClaudeRelaySession != relayFixtureApp {
		t.Fatalf("ledger replay lost the current relay episode: %+v", episode)
	}
}

func TestClaudeRelayDoesNotRepeatUnreadSourceAfterTurn(t *testing.T) {
	e, ctx, sender, _, _ := claudeRelayFixture(t)
	sent := contactReplayDo(t, e, ctx, &core.Op{
		Kind: core.OpSendMessage, Token: sender, To: "target", MsgType: core.MsgQuestion,
		Body: "the original source needs a relay",
	})
	source := sent["msg_serial"].(uint64)
	if got := sent["delivery"].(core.Result)["relay_source_serial"]; got != source {
		t.Fatalf("setup: initial source was not relayed: %v", sent)
	}
	if _, err := e.HookPoll(ctx, relayFixtureThread, "UserPromptSubmit", "", false, false); err != nil {
		t.Fatal(err)
	}
	markClaudeRelayTargetClosed(t, e, ctx)
	onLoop(t, ctx, e, func(st *core.State) {
		target := st.Agents["target"]
		if !st.Messages[source].RelayableClaudeAsk() || st.ActiveClaudeRelay(target) != nil {
			t.Error("setup: expected a closed relay episode and a still unread source")
			return
		}
		before := target.ClaudeRelay.NoticeSerial
		e.relayPendingClaudeAsks(target, relayFixtureApp)
		if target.ClaudeRelay.NoticeSerial != before {
			t.Errorf("the same source %d produced a second relay notice", source)
		}
	})
}

// Mail that would alert the person for an unreachable seat goes to an opted-in
// relay first. A handoff once skipped the relay and alerted the person.
func TestClaudeRelayCoversEveryContactEligibleMail(t *testing.T) {
	for _, tc := range []struct {
		name, kind, priority string
		relayed              bool
	}{
		{"handoff", core.MsgHandoff, "", true},
		{"high-priority notify", core.MsgNotify, "high", true},
		{"ordinary notify", core.MsgNotify, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, ctx, sender, _, _ := claudeRelayFixture(t)
			res, err := e.Do(ctx, &core.Op{
				Kind: core.OpSendMessage, Token: sender, To: "target", MsgType: tc.kind,
				RequestPriority: tc.priority, Body: "PRIVATE-SOURCE-MAIL", OpID: "contact-eligible",
			})
			if err != nil || res["ok"] != true {
				t.Fatalf("send: %v / %v", res, err)
			}
			serial := res["msg_serial"].(uint64)
			folded := replayed(t, ctx, e, e.led.(*memLedger))
			episode := folded.ActiveClaudeRelay(folded.Agents["target"])
			if !tc.relayed {
				if episode != nil {
					t.Fatalf("ordinary FYI reached the relay: %+v", episode)
				}
				return
			}
			if episode == nil || episode.SourceSerial != serial || episode.RelayAgent != "relay" {
				t.Fatalf("contact-eligible mail was not relayed: %+v / %v", episode, res["delivery"])
			}
			want := fmt.Sprintf("Dibs: new %s from sender, message #%d.", tc.kind, serial)
			if got := folded.Messages[episode.NoticeSerial].Body; got != want {
				t.Fatalf("relay notice = %q, want %q", got, want)
			}
			if len(folded.Contacts) != 0 {
				t.Fatalf("the person was alerted although a relay took it: %v", folded.Contacts)
			}
		})
	}
}

func claudeRelayFixture(t *testing.T) (*Engine, context.Context, string, string, string) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	now := time.Now().UTC()
	st := core.NewState("relay-fixture", core.DefaultLimits())
	e := New(st, &memLedger{}, claudeColdTestProber{liveStart: now})
	go e.Run(ctx)
	t.Cleanup(func() { stop(); <-e.Done() })
	register := func(name, session string, pid int, info *core.AgentInfo) string {
		t.Helper()
		r, err := e.Do(ctx, &core.Op{Kind: core.OpRegister, Name: name, SessionID: session, PID: pid, Agent: info})
		if err != nil || r["token"] == nil {
			t.Fatalf("register %s: %v / %v", name, r, err)
		}
		token := r["token"].(string)
		if _, err := e.Do(ctx, &core.Op{Kind: core.OpAckBoard, Token: token}); err != nil {
			t.Fatal(err)
		}
		return token
	}
	info := func() *core.AgentInfo {
		return &core.AgentInfo{Surface: harnessenv.ClaudeDesktop, Harness: "Claude Code", HostID: e.HostID()}
	}
	optedIn := func() *core.AgentInfo {
		t.Helper()
		info := info()
		// Decode the incoming ledger vocabulary so the behavioral control also
		// runs against the original implementation, which ignores the field.
		if err := json.Unmarshal([]byte(`{"claude_relay":"enabled"}`), info); err != nil {
			t.Fatal(err)
		}
		return info
	}
	sender := register("sender", "sender-thread", 22222, optedIn())
	remote := optedIn()
	remote.HostID = "other-host"
	register("a-remote", "remote-thread", 22222, remote)
	register("b-dead", "dead-thread", 11111, optedIn())
	relay := register("relay", "relay-thread", 22222, optedIn())
	target := register("target", relayFixtureThread, 0, info())
	onLoop(t, ctx, e, func(st *core.State) { st.Agents["sender"].Role = core.RoleCoordinator })
	markClaudeRelayTargetClosed(t, e, ctx)
	return e, ctx, sender, relay, target
}

func markClaudeRelayTargetClosed(t *testing.T, e *Engine, ctx context.Context) {
	t.Helper()
	onLoop(t, ctx, e, func(st *core.State) {
		l := st.Agents["target"]
		delete(e.seen, l.ID)
		delete(e.hookAlive, l.ID)
		l.LastCoordination = time.Now().Add(-contactActivityGrace)
		e.noteAppBinding(l, "waiting-thread-open")
		alert := e.appBindings[l.ID]
		alert.appSession = relayFixtureApp
		e.appBindings[l.ID] = alert
	})
}

func TestClaudeRelayFallsBackToGroupedHumanAlert(t *testing.T) {
	e, ctx, sender, relay, _ := claudeRelayFixture(t)
	e.SetHumanNotifier(noContactDesktop{})
	feed, detach, relayAttachErr := e.AttachHumanRelay()
	if relayAttachErr != nil {
		t.Fatal(relayAttachErr)
	}
	t.Cleanup(detach)
	onLoop(t, ctx, e, func(st *core.State) {
		l := st.Agents["target"]
		now := time.Now()
		op := &core.Op{Kind: core.OpClaudeColdObserved, ColdClaudeSince: now, ColdClaudeSeats: []core.ClaudeColdSeat{{
			Agent: l.ID, CreatedSerial: l.CreatedSerial, Session: relayFixtureThread, AppSession: relayFixtureApp,
		}}}
		if err := st.Admit(op); err != nil {
			t.Error("setup cold roster:", err)
			return
		}
		if _, err := e.applyAndLedger(op, now); err != nil {
			t.Error("persist cold roster:", err)
		}
	})
	send := func() core.Result {
		t.Helper()
		r, err := e.Do(ctx, &core.Op{
			Kind: core.OpSendMessage, Token: sender, To: "target",
			MsgType: core.MsgRequest, Body: "private queued work",
		})
		if err != nil {
			t.Fatal(err)
		}
		return r["delivery"].(core.Result)
	}
	if delivery := send(); delivery["relay_agent"] != "relay" || len(feed) != 0 {
		t.Fatalf("an assigned relay also offered a human alert: %v", delivery)
	}
	if _, err := e.Do(ctx, &core.Op{
		Kind: core.OpUpdate, Token: relay,
		Agent: &core.AgentInfo{ClaudeRelay: core.ClaudeRelayDisabled},
	}); err != nil {
		t.Fatal(err)
	}
	if delivery := send(); delivery["relay_agent"] != nil || delivery["relay"] == nil {
		t.Fatalf("fallback after opt-out: %v", delivery)
	}
	select {
	case notification := <-feed:
		if notification.Type != core.MsgNotify || !strings.Contains(notification.Body, "Claude Desktop") ||
			strings.Contains(notification.Body, "private queued work") {
			t.Errorf("expected the ordinary factual grouped alert: %+v", notification)
		}
	default:
		t.Error("missing human fallback after relay opt-out")
	}
}

func TestClaudeRelayAfterBackgroundRouteProbe(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := filepath.Join(home, "Library", "Application Support", "Claude", "claude-code-sessions", "account", "org")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	record := fmt.Sprintf(`{"sessionId":%q,"cliSessionId":%q}`, relayFixtureApp, relayFixtureThread)
	if err := os.WriteFile(filepath.Join(dir, relayFixtureApp+".json"), []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	e, ctx, sender, _, _ := claudeRelayFixture(t)
	onLoop(t, ctx, e, func(*core.State) { delete(e.appBindings, "target") })
	result, err := e.Do(ctx, &core.Op{
		Kind: core.OpSendMessage, Token: sender, To: "target", MsgType: core.MsgQuestion, Body: "private question",
	})
	if err != nil {
		t.Fatal(err)
	}
	deadline, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tick := time.NewTicker(15 * time.Millisecond)
	defer tick.Stop()
	for {
		diagnostic, err := e.DiagnoseWake(deadline, sender, "target")
		if err != nil {
			t.Fatal("background route probe did not record relay:", err)
		}
		if diagnostic["relay_agent"] == "relay" && diagnostic["relay_source_serial"] == result["msg_serial"] {
			return
		}
		select {
		case <-deadline.Done():
			t.Fatalf("background route probe did not assign relay: %v", diagnostic)
		case <-tick.C:
		}
	}
}

func TestClaudeColdSendRelayOptInHint(t *testing.T) {
	for _, tc := range []struct {
		name, kind             string
		senderDesktop, optedIn bool
		wantHint               bool
	}{
		{name: "no alternate on target host", kind: core.MsgRequest, wantHint: true},
		{name: "configured relay is offline", kind: core.MsgQuestion, optedIn: true},
		{name: "sender can relay", kind: core.MsgQuestion, senderDesktop: true},
		{name: "FYI", kind: core.MsgNotify},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, ctx, sender, _, _ := claudeRelayFixture(t)
			onLoop(t, ctx, e, func(st *core.State) {
				st.Agents["relay"].Agent.ClaudeRelay = core.ClaudeRelayDisabled
				st.Agents["target"].Agent.ClaudeRelay = core.ClaudeRelayEnabled
				if !tc.optedIn {
					st.Agents["b-dead"].Agent.ClaudeRelay = core.ClaudeRelayDisabled
				}
				if !tc.senderDesktop {
					st.Agents["sender"].Agent.Surface = ""
				}
			})
			res, err := e.Do(ctx, &core.Op{
				Kind: core.OpSendMessage, Token: sender, To: "target", MsgType: tc.kind,
				Body: "private source mail",
			})
			if err != nil || res["ok"] != true {
				t.Fatalf("send: %v / %v", res, err)
			}
			delivery, _ := res["delivery"].(core.Result)
			if delivery["session"] != relayFixtureApp || delivery["relay_agent"] != nil ||
				(delivery["relay"] != nil) != tc.senderDesktop {
				t.Fatalf("setup: unexpected closed-seat route: %v", delivery)
			}
			note, _ := res["note"].(string)
			if got := strings.Contains(note, "update(claude_relay:true)"); got != tc.wantHint {
				t.Fatalf("opt-in hint present = %t, want %t in %q", got, tc.wantHint, note)
			}
		})
	}
}
