// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/ledger"
)

// Build real historical delivery receipts and accepted work in an encrypted
// ledger. Every measurement enters through MCP after production replay/boot;
// no page, notification cache or new feature flag is installed by the fixture.
func boundedMailServer(t *testing.T) (*httptest.Server, []uint64, *engine.Engine) {
	t.Helper()
	dir := t.TempDir()
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	led, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"), "bounded", box)
	if err != nil {
		t.Fatal(err)
	}
	st := core.NewState("bounded", core.DefaultLimits())
	now := time.Now().Add(-time.Hour)
	apply := func(op *core.Op) core.Result {
		t.Helper()
		res, _, e := st.Apply(op, now)
		if e != nil {
			t.Fatalf("setup %s: %v", op.Kind, e)
		}
		if e = led.Append(st.Serial, now, op); e != nil {
			t.Fatal(e)
		}
		return res
	}
	for _, name := range []string{"sender", "reader"} {
		apply(&core.Op{Kind: core.OpRegister, Name: name, NewToken: name + "-token", Nonce: name + "-nonce", SessionID: name + "-session", AgentKind: core.KindPersistent})
		apply(&core.Op{Kind: core.OpAckBoard, Token: name + "-token"})
	}
	var fyis []uint64
	for i := range 140 {
		res := apply(&core.Op{Kind: core.OpSendMessage, Token: "sender-token", To: "reader", MsgType: core.MsgNotify, Body: fmt.Sprintf("FYI %d %s", i, strings.Repeat("substantial retained message ", 70))})
		fyis = append(fyis, res["msg_serial"].(uint64))
	}
	apply(&core.Op{Kind: core.OpMarkDelivered, MsgSerials: fyis})
	var owed []uint64
	for i := range 2 {
		res := apply(&core.Op{Kind: core.OpSendMessage, Token: "sender-token", To: "reader", MsgType: core.MsgRequest, Body: fmt.Sprintf("owed work %d", i), DeadlineSec: 86400})
		id := res["msg_serial"].(uint64)
		owed = append(owed, id)
		apply(&core.Op{Kind: core.OpRespond, Token: "reader-token", MsgSerial: id, Disposition: "approve"})
	}
	replay := core.NewState("bounded", core.DefaultLimits())
	var events []core.Event
	led.OnEvents = func(x []core.Event) { events = append(events, x...) }
	if _, err = led.Replay(replay); err != nil {
		t.Fatal(err)
	}
	eng := engine.New(replay, led, nil, events)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { eng.Run(ctx); close(done) }()
	srv := httptest.NewServer(New(eng))
	t.Cleanup(func() {
		srv.Close()
		cancel()
		<-done
		if err := led.Close(); err != nil {
			t.Error(err)
		}
	})
	return srv, owed, eng
}

func TestBoundedMailboxPrioritizesOwedWorkAndPagesEveryFYI(t *testing.T) {
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		for _, method := range []string{"inbox", "check_in"} {
			t.Run(version+"/"+method, func(t *testing.T) {
				srv, owed, eng := boundedMailServer(t)
				first := waitingCall(t, srv, version, method, map[string]any{"token": "reader-token"})
				mail, ok := first["inbox"].([]any)
				if !ok || len(mail) < 2 {
					t.Fatalf("missing owed work page: %v", first)
				}
				for i, id := range owed {
					if mail[i].(map[string]any)["serial"] != float64(id) {
						t.Fatalf("owed request %d not first: %v", id, mail[:2])
					}
				}
				seen := map[float64]bool{}
				page := first
				for step := 0; step < 160; step++ {
					raw, err := json.Marshal(page)
					if err != nil {
						t.Fatal(err)
					}
					if method == "inbox" && len(raw) > 16384 {
						t.Fatalf("inbox exceeds16KiB: %d", len(raw))
					}
					items := page["inbox"].([]any)
					if len(items) > 8 {
						t.Fatalf("unbounded page length: %d", len(items))
					}
					for _, v := range items {
						id := v.(map[string]any)["serial"].(float64)
						if seen[id] {
							t.Fatalf("pagination repeated %v", id)
						}
						seen[id] = true
					}
					cursor, _ := page["next_cursor"].(string)
					if cursor == "" {
						break
					}
					if err := eng.SetRateTokens(context.Background(), "reader", 60); err != nil {
						t.Fatal(err)
					}
					page = waitingCall(t, srv, version, "inbox", map[string]any{"token": "reader-token", "cursor": cursor})
				}
				if len(seen) != 142 {
					t.Fatalf("pagination lost retained mail: got%d want142", len(seen))
				}
			})
		}
	}
}

func TestFYIFullPresentationClearsWithoutAckAndKeepsOwedWork(t *testing.T) {
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		t.Run(version, func(t *testing.T) {
			srv, owed, eng := boundedMailServer(t)
			page := waitingCall(t, srv, version, "inbox", map[string]any{"token": "reader-token"})
			presented := 0
			for step := 0; step < 160; step++ {
				for _, v := range page["inbox"].([]any) {
					item := v.(map[string]any)
					if item["type"] != "notify" {
						continue
					}
					id := uint64(item["serial"].(float64))
					m := mailboxReceipt(t, eng, id)
					if item["body"] != m.Body || item["body_truncated"] == true || !m.Consumed || m.AckedAt == 0 {
						t.Fatalf("complete bounded FYI presentation was not consumed: %v %+v", item, m)
					}
					presented++
				}
				cursor, _ := page["next_cursor"].(string)
				if cursor == "" {
					break
				}
				if err := eng.SetRateTokens(context.Background(), "reader", 60); err != nil {
					t.Fatal(err)
				}
				page = waitingCall(t, srv, version, "inbox", map[string]any{"token": "reader-token", "cursor": cursor})
			}
			if presented != 140 {
				t.Fatalf("presented %d FYIs, want140", presented)
			}
			for _, id := range owed {
				m := mailboxReceipt(t, eng, id)
				if !m.Owed(time.Now()) {
					t.Fatal("presentation consumed owed request")
				}
			}
			for _, event := range []string{"UserPromptSubmit", "Stop", "SessionStart", "UserPromptSubmit"} {
				got := waitingCall(t, srv, version, "hook_poll", map[string]any{"session_id": "reader-session", "event": event})
				if strings.Contains(fmt.Sprint(got), "FYI") || got["decision"] == "block" {
					t.Fatalf("presented FYIs reminded or bought a turn: %v", got)
				}
			}
			// Read the newest FYI: the existing 128-terminal retention cap may
			// evict the oldest twelve after this 140-item traversal.
			full := waitingCall(t, srv, version, "read_mail", map[string]any{"token": "reader-token", "msg_serial": 144})
			if !strings.Contains(fmt.Sprint(full), "substantial retained message") {
				t.Fatal("consumed FYI lost recent read_mail retention")
			}
		})
	}
}

func TestPresentedFYIStaysQuietAndReadable(t *testing.T) {
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		for _, route := range []string{"Stop", "oversized read_mail"} {
			t.Run(version+"/"+route, func(t *testing.T) {
				srv, _ := newServer(t)
				reader := toolCall(t, srv, "register", map[string]any{"name": "reader", "session_id": "reader-session"})
				sender := toolCall(t, srv, "register", map[string]any{"name": "sender"})
				r := waitingCall(t, srv, version, "send", map[string]any{"token": sender["token"], "to": "reader", "type": "notify", "body": strings.Repeat("oversized FYI ", 2000)})
				id := uint64(r["msg_serial"].(float64))
				eng := srv.Config.Handler.(*Server).eng
				var first map[string]any
				if route == "Stop" {
					first = waitingCall(t, srv, version, "hook_poll", map[string]any{"session_id": "reader-session", "event": "Stop"})
					if !strings.Contains(fmt.Sprint(first), "continued in read_mail") {
						t.Fatalf("setup: hook did not shorten the FYI: %v", first)
					}
				} else {
					first = waitingCall(t, srv, version, "read_mail", map[string]any{"token": reader["token"], "msg_serial": id})
					if !strings.Contains(fmt.Sprint(first), strings.Repeat("oversized FYI ", 2000)) {
						t.Fatal("setup: oversized read lost body")
					}
				}
				if mailboxReceipt(t, eng, id).Consumed {
					t.Fatalf("shortened hook or oversized read falsely consumed FYI: %s", route)
				}
				for _, event := range []string{"UserPromptSubmit", "Stop", "SessionStart"} {
					got := waitingCall(t, srv, version, "hook_poll", map[string]any{"session_id": "reader-session", "event": event})
					if got["decision"] == "block" || strings.Contains(fmt.Sprint(got), "oversized FYI") {
						t.Fatalf("the previously presented FYI bought another turn or repeated its body: %v", got)
					}
					if event != "SessionStart" && strings.Contains(fmt.Sprint(got), fmt.Sprintf("#%d", id)) {
						t.Fatalf("the previously presented FYI was raised at %s: %v", event, got)
					}
				}
				full := waitingCall(t, srv, version, "read_mail", map[string]any{"token": reader["token"], "msg_serial": id})
				if !strings.Contains(fmt.Sprint(full), strings.Repeat("oversized FYI ", 2000)) {
					t.Fatal("the shown FYI's full body was unavailable on explicit read")
				}
				waitingCall(t, srv, version, "ack", map[string]any{"token": reader["token"], "msg_serial": id})
			})
		}
	}
}

func TestNaturalHookKeepsSeenBacklogQuietAndRecoversNewMail(t *testing.T) {
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		t.Run(version, func(t *testing.T) {
			srv, _, _ := boundedMailServer(t)
			hook := func(event string) string {
				t.Helper()
				got := waitingCall(t, srv, version, "hook_poll", map[string]any{"session_id": "reader-session", "event": event})
				if got["systemMessage"] != nil || got["decision"] == "block" {
					t.Fatalf("%s notified the person or extended a turn: %v", event, got)
				}
				h, _ := got["hookSpecificOutput"].(map[string]any)
				text, _ := h["additionalContext"].(string)
				return text
			}
			for _, event := range []string{"Stop", "UserPromptSubmit"} {
				if text := hook(event); text != "" {
					t.Fatalf("%s repeated the seen backlog: %q", event, text)
				}
			}
			if text := hook("SessionStart"); !strings.HasPrefix(text, "Pending: 140 unacknowledged messages ") ||
				!strings.Contains(text, "and 137 more") || strings.Contains(text, "substantial retained message") {
				t.Fatalf("session start did not summarize the seen backlog: %q", text)
			}
			sent := waitingCall(t, srv, version, "send", map[string]any{
				"token": "sender-token", "to": "reader", "type": "question", "body": "one new question",
			})
			if id, ok := sent["msg_serial"].(float64); !ok ||
				!strings.Contains(hook("UserPromptSubmit"), fmt.Sprintf("read_mail(%d)", uint64(id))) {
				t.Fatal("a natural prompt did not carry the new question reference")
			}
			if text := hook("UserPromptSubmit"); text != "" {
				t.Fatalf("the next prompt repeated the question reference: %q", text)
			}
		})
	}
}

// New mail leads the page, ahead of work the agent already owes.
//
// Seven agents in the 2026-10-18 fleet survey found a new question on page
// three behind parked, approved requests up to thirteen days old, and paid
// three inbox calls per wake to reach it. Owed work loses nothing by coming
// second: it is listed in owed_work on every call and is next on the page.
func TestNewMailLeadsThePageAheadOfOwedWork(t *testing.T) {
	srv, owed, eng := boundedMailServer(t)
	sent := waitingCall(t, srv, "2026-07-28", "send", map[string]any{
		"token": "sender-token", "to": "reader", "type": "question", "body": "a new question",
	})
	fresh, ok := sent["msg_serial"].(float64)
	if !ok {
		t.Fatalf("setup: send returned no serial: %v", sent)
	}
	if err := eng.SetRateTokens(context.Background(), "reader", 60); err != nil {
		t.Fatal(err)
	}
	page := waitingCall(t, srv, "2026-07-28", "check_in", map[string]any{"token": "reader-token"})
	mail, _ := page["inbox"].([]any)
	if len(mail) < 3 {
		t.Fatalf("setup: page holds %d items, want the question and both owed requests: %v", len(mail), page)
	}
	if mail[0].(map[string]any)["serial"] != fresh {
		t.Errorf("first item is %v, want the new question %v ahead of owed work", mail[0].(map[string]any)["serial"], fresh)
	}
	for i, id := range owed {
		if mail[i+1].(map[string]any)["serial"] != float64(id) {
			t.Errorf("owed request %d is not right behind the new mail: %v", id, mail[:3])
		}
	}
}

// An FYI a wake only ANNOUNCED is still unseen, so it leads owed work too.
//
// codex-k7-0, 2026-10-18: with eleven owed requests, a broadcast its wake had
// announced (a pointer, its body trimmed) sat on page three. The first
// unseen-first rule kept announced FYIs with the seen ones.
func TestAnAnnouncedButUnshownFYILeadsOwedWork(t *testing.T) {
	const version = "2026-07-28"
	srv, _ := newServer(t)
	eng := srv.Config.Handler.(*Server).eng
	reader := toolCall(t, srv, "register", map[string]any{"name": "reader", "session_id": "reader-session"})
	sender := toolCall(t, srv, "register", map[string]any{"name": "sender"})
	for i := range 9 {
		r := waitingCall(t, srv, version, "send", map[string]any{
			"token": sender["token"], "to": "reader", "type": "request", "body": fmt.Sprint("work ", i),
		})
		waitingCall(t, srv, version, "respond", map[string]any{
			"token": reader["token"], "msg_serial": r["msg_serial"], "disposition": "approve",
		})
		if err := eng.SetRateTokens(context.Background(), "reader", 60); err != nil {
			t.Fatal(err)
		}
	}
	r := waitingCall(t, srv, version, "send", map[string]any{
		"token": sender["token"], "to": "reader", "type": "notify", "body": strings.Repeat("broadcast ", 2000),
	})
	id := uint64(r["msg_serial"].(float64))
	stop := waitingCall(t, srv, version, "hook_poll", map[string]any{"session_id": "reader-session", "event": "Stop"})
	if !strings.Contains(fmt.Sprint(stop), "continued in read_mail") {
		t.Fatalf("setup: the hook did not announce a trimmed FYI: %v", stop)
	}
	if m := mailboxReceipt(t, eng, id); m.NotifyAnnouncedAt == 0 || m.State != core.MsgStatePending {
		t.Fatalf("setup: want an announced, still-pending FYI, got announced %d state %q", m.NotifyAnnouncedAt, m.State)
	}
	page := waitingCall(t, srv, version, "check_in", map[string]any{"token": reader["token"], "limit": 3})
	mail, _ := page["inbox"].([]any)
	if len(mail) == 0 || mail[0].(map[string]any)["serial"] != float64(id) {
		t.Errorf("the announced FYI is not first ahead of owed work: %v", page["inbox"])
	}
}

// An FYI a wake already announced is not repeated on every write: "43
// announced FYIs awaiting presentation" rode on each send, declare and respond
// reply (agenxy-dev-0, gpt-agenxy-dev-1, 2026-10-21 survey). check_in still
// counts and lists it.
func TestAnAnnouncedFYIIsNotRepeatedOnEveryWrite(t *testing.T) {
	const version = "2026-07-28"
	srv, _ := newServer(t)
	eng := srv.Config.Handler.(*Server).eng
	reader := toolCall(t, srv, "register", map[string]any{"name": "reader", "session_id": "reader-session"})
	sender := toolCall(t, srv, "register", map[string]any{"name": "sender"})
	r := waitingCall(t, srv, version, "send", map[string]any{
		"token": sender["token"], "to": "reader", "type": "notify", "body": strings.Repeat("broadcast ", 2000),
	})
	id := uint64(r["msg_serial"].(float64))
	waitingCall(t, srv, version, "hook_poll", map[string]any{"session_id": "reader-session", "event": "Stop"})
	if m := mailboxReceipt(t, eng, id); m.NotifyAnnouncedAt == 0 || m.State != core.MsgStatePending {
		t.Fatalf("setup: want an announced, still-pending FYI, got announced %d state %q", m.NotifyAnnouncedAt, m.State)
	}
	written := waitingCall(t, srv, version, "update", map[string]any{"token": reader["token"], "description": "routine"})
	if w, _ := written["waiting"].(string); strings.Contains(w, "announced") || strings.Contains(w, "unread") {
		t.Errorf("a routine write repeated the announced FYI: %q", w)
	}
	page := waitingCall(t, srv, version, "check_in", map[string]any{"token": reader["token"]})
	if counts, _ := page["mail_counts"].(map[string]any); counts["announced_fyis"] != float64(1) {
		t.Errorf("check_in must still count it: %v", page["mail_counts"])
	}
}
