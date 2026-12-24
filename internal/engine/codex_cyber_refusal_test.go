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

// ChatGPT's cybersecurity classifier refused a long-running thread's turns,
// and every wake into it was refused again. The stuck notice said only
// "consecutive Codex turn failures", which reads as a broken hook or a stuck
// thread. The cause is the thread's content and the remedy is the person's,
// so the notice and diagnose_wake name it. Nothing holds the agent's wakes:
// a refusal has no reset time, and a person may fix it at any moment.
//
// misalignment_policy_violation ("blocked by our safety systems. Reason:
// Potentially unintended activity") arrived on 2026-12-10 with the same shape
// and was reported as a bare error until it was named here too.
func TestStuckNoticeNamesACyberPolicyRefusal(t *testing.T) {
	for _, tc := range []struct{ code, message, notice string }{
		{"cyber_policy", "This content was flagged for possible cybersecurity risk.", "cyber_policy"},
		{
			"misalignment_policy_violation",
			"This request was blocked by our safety systems. Reason: Potentially unintended activity.",
			"misalignment_policy_violation",
		},
	} {
		t.Run(tc.code, func(t *testing.T) { stuckNoticeNamesRefusal(t, tc.code, tc.message, tc.notice) })
	}
}

func stuckNoticeNamesRefusal(t *testing.T, code, message, notice string) {
	f := newAcceptedContactFixture(t)
	coordinator := f.senderWakeOp(t, &core.Op{Kind: core.OpRegister, Name: "lead"})["token"].(string)
	if _, err := f.e.GrantRole(f.ctx, "lead", core.RoleCoordinator); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(os.Getenv("CODEX_HOME"), "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(dir, "rollout-cyber-"+testcodexipc.Thread+".jsonl"))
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
	for _, id := range []string{"c1", "c2", "c3"} {
		write(time.Now().UTC(), map[string]any{"type": "task_started", "turn_id": id})
		write(time.Now().UTC(), map[string]any{
			"type": "task_complete", "turn_id": id, "duration_ms": 15000, "last_agent_message": nil,
			"error": map[string]any{
				"codex_error_info": code,
				"message":          message,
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
		t.Fatal("setup: three refused turns did not produce the stuck notice")
	}
	if !strings.Contains(text, notice) || !strings.Contains(text, "Review the refusal and the task scope") {
		t.Fatalf("stuck notice does not name the %s refusal: %q", code, text)
	}
	diagnosis, err := f.e.DiagnoseWake(f.ctx, coordinator, "worker")
	if err != nil {
		t.Fatal(err)
	}
	view, _ := diagnosis["last_queue_observation"].(core.Result)
	if view["cause"] != code {
		t.Fatalf("diagnose_wake does not carry the refusal cause: %v", diagnosis)
	}
	if _, err := f.e.query(f.ctx, func() core.Result {
		if u := f.e.currentUsageWake(f.e.state.Agents["worker"]); u != nil && u.view["usage_wake"] == "held" {
			t.Errorf("a %s refusal must not hold wakes", code)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
