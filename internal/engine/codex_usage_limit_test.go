// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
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
	for _, id := range []string{"q1", "q2", "q3"} {
		write(time.Now().UTC(), map[string]any{"type": "task_started", "turn_id": id})
		write(time.Now().UTC(), map[string]any{
			"type": "task_complete", "turn_id": id, "duration_ms": 900, "last_agent_message": nil,
			"error": map[string]any{
				"codex_error_info": "usage_limit_exceeded",
				"message":          "You’ve hit your usage limit. Visit https://chatgpt.com/settings/usage to purchase more credits or try again at Dec 9th, 2026 11:38 PM.",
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
}
