// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

// When the ChatGPT account runs out of usage every turn ends at once, and the
// stuck notice used to say only "consecutive Codex turn failures", which sent
// a coordinator looking at hooks and threads. The notice and diagnose_wake now
// name the account cause and ChatGPT's own reset time.
func TestStuckNoticeNamesAnExhaustedUsageLimit(t *testing.T) {
	f := newAcceptedContactFixture(t)
	coordinator := f.senderWakeOp(t, &core.Op{Kind: core.OpRegister, Name: "lead"})["token"].(string)
	if _, err := f.e.GrantRole(f.ctx, "lead", core.RoleCoordinator); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(os.Getenv("CODEX_HOME"), "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(dir, "rollout-quota-"+testcodexipc.Thread+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	enc := json.NewEncoder(file)
	write := func(at time.Time, payload map[string]any) {
		t.Helper()
		if err := enc.Encode(map[string]any{"type": "event_msg", "timestamp": at, "payload": payload}); err != nil {
			t.Fatal(err)
		}
	}
	prior := time.Now().UTC().Add(-time.Minute)
	meta := map[string]any{"type": "session_meta", "timestamp": prior, "payload": map[string]any{"id": testcodexipc.Thread}}
	if err := enc.Encode(meta); err != nil {
		t.Fatal(err)
	}
	write(prior, map[string]any{"type": "task_started", "turn_id": "earlier-turn"})
	f.send(t, core.MsgRequest, 1)
	waitSenderWakeUpdate(t, f, "queued behind a running turn")
	reset := time.Now().Add(3 * time.Hour).Truncate(time.Minute)
	day := reset.Day()
	suffix := "th"
	switch {
	case day%10 == 1 && day != 11:
		suffix = "st"
	case day%10 == 2 && day != 12:
		suffix = "nd"
	case day%10 == 3 && day != 13:
		suffix = "rd"
	}
	resetText := reset.Format("Jan ") + strconv.Itoa(day) + suffix + reset.Format(", 2006 3:04 PM")
	for _, id := range []string{"q1", "q2", "q3"} {
		write(time.Now().UTC(), map[string]any{"type": "task_started", "turn_id": id})
		write(time.Now().UTC(), map[string]any{
			"type": "task_complete", "turn_id": id, "duration_ms": 900, "last_agent_message": nil,
			"error": map[string]any{
				"codex_error_info": "usage_limit_exceeded",
				"message":          "You’ve hit your usage limit. Visit https://chatgpt.com/settings/usage to purchase more credits or try again at " + resetText + ".",
			},
		})
	}
	var text string
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && text == "" {
		if _, err := f.e.query(f.ctx, func() core.Result {
			for _, n := range f.e.notices["lead"] {
				if n.Kind == "wake.turn_stuck" {
					text = n.Text
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		<-time.After(15 * time.Millisecond)
	}
	if text == "" {
		t.Fatal("setup: three failed turns did not produce the stuck notice")
	}
	if !strings.Contains(text, "usage limit is reached") || !strings.Contains(text, "try again at") {
		t.Fatalf("stuck notice does not name the usage limit or its reset: %q", text)
	}
	diagnosis, err := f.e.DiagnoseWake(f.ctx, coordinator, "worker")
	if err != nil {
		t.Fatal(err)
	}
	view, _ := diagnosis["last_queue_observation"].(core.Result)
	if view["cause"] != "usage_limit" || view["retry_at"] == nil {
		t.Fatalf("diagnose_wake does not carry the cause and reset: %v", diagnosis)
	}

	// Until the reset every wake starts a turn that ends at once, so new mail
	// waits rather than starting one.
	var hold time.Time
	if _, err := f.e.query(f.ctx, func() core.Result {
		hold = f.e.usageLimitHold(f.e.state.Agents["worker"], time.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !hold.Equal(reset) {
		t.Fatalf("usage-limit hold = %v, want ChatGPT's reset %v", hold, reset)
	}
	if _, err := f.e.query(f.ctx, func() core.Result {
		if !f.e.usageLimitHold(f.e.state.Agents["worker"], reset.Add(time.Second)).IsZero() {
			t.Error("the hold outlived ChatGPT's reset time")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Through the door production uses: mail sent during the hold reaches no
	// app input at all.
	before := len(f.ipc.Inputs())
	held := &core.Op{
		Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgRequest, Body: "held during the usage limit",
	}
	if _, err := f.e.Do(f.ctx, held); err != nil {
		t.Fatal(err)
	}
	<-time.After(500 * time.Millisecond)
	waitWakeDone(t, f.e, "worker")
	if got := len(f.ipc.Inputs()); got != before {
		t.Fatalf("a wake reached the app during the usage-limit hold: inputs %d, want %d", got, before)
	}
	// A successful turn, such as the person typing after buying more usage,
	// lifts the hold before the reset.
	write(time.Now().UTC(), map[string]any{"type": "task_started", "turn_id": "ok"})
	write(time.Now().UTC(), map[string]any{
		"type": "task_complete", "turn_id": "ok", "duration_ms": 9000, "last_agent_message": "fixture reply",
	})
	deadline = time.Now().Add(10 * time.Second)
	for {
		if _, err := f.e.query(f.ctx, func() core.Result {
			hold = f.e.usageLimitHold(f.e.state.Agents["worker"], time.Now())
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if hold.IsZero() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a successful turn did not lift the usage-limit hold")
		}
		<-time.After(15 * time.Millisecond)
	}
}
