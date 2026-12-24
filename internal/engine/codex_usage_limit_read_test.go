// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

// The recipient normally reads mail BEFORE completing its turn. Reading must
// settle sender receipts without discarding terminal account-health evidence.
// All state transitions enter through real sends, ReadMail and rollout events.
func TestUsageLimitSuccessAfterMailReadAllowsNextAppInput(t *testing.T) {
	f := newAcceptedContactFixture(t)
	dir := filepath.Join(os.Getenv("CODEX_HOME"), "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(dir, "rollout-read-limit-"+testcodexipc.Thread+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	enc := json.NewEncoder(file)
	if err := enc.Encode(map[string]any{"type": "session_meta", "payload": map[string]string{"id": testcodexipc.Thread}}); err != nil {
		t.Fatal(err)
	}
	write := func(payload map[string]any) {
		t.Helper()
		if err := enc.Encode(map[string]any{"type": "event_msg", "timestamp": time.Now().UTC(), "payload": payload}); err != nil {
			t.Fatal(err)
		}
	}
	id, _ := f.send(t, core.MsgRequest, 1)
	reset := time.Now().Add(24 * time.Hour)
	day, suffix := reset.Day(), "th"
	if day%100 < 11 || day%100 > 13 {
		switch day % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	resetText := reset.Format("Jan ") + strconv.Itoa(day) + suffix + reset.Format(", 2006 3:04 PM")
	write(map[string]any{"type": "task_started", "turn_id": "limited"})
	write(map[string]any{
		"type": "task_complete", "turn_id": "limited", "duration_ms": 900, "last_agent_message": nil,
		"error": map[string]any{
			"codex_error_info": "usage_limit_exceeded",
			"message":          "You’ve hit your usage limit; try again at " + resetText + ".",
		},
	})
	wait := func(wantSuccess bool) bool {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for {
			v, queryErr := f.e.query(f.ctx, func() core.Result {
				l := f.e.state.Agents["worker"]
				r := f.e.codexTurnReport(l)
				if wantSuccess {
					return core.Result{"ready": r != nil && r.Failures == 0 && f.e.codexTurnCauses[l.ID].cause == ""}
				}
				return core.Result{"ready": r != nil && r.Failures == 1 && f.e.codexTurnCauses[l.ID].cause == harnessenv.CodexCauseUsageLimit}
			})
			if queryErr != nil {
				t.Fatal(queryErr)
			}
			if v["ready"] == true {
				return true
			}
			if time.Now().After(deadline) {
				return false
			}
			<-time.After(10 * time.Millisecond)
		}
	}
	if !wait(false) {
		v, _ := f.e.query(f.ctx, func() core.Result {
			return core.Result{"report": f.e.state.Agents["worker"].CodexTurnReport, "cause": f.e.codexTurnCauses["worker"], "watch": f.e.senderWakeWatches["worker"] != nil}
		})
		t.Fatalf("setup: actual failed rollout did not establish a usage-limit hold: %v; rollout %+v", v, harnessenv.ReadWakeTurn(testcodexipc.Thread, time.Now()))
	}
	if _, err := f.e.ReadMail(f.ctx, f.worker, id, false); err != nil {
		t.Fatal("setup recipient read:", err)
	}
	// Production trims receipt watches during its maintenance sweep. Drive
	// that real writer path before the terminal event, not the trim helper.
	if got := f.sweep(t, time.Now(), id); got["pending"] != false {
		t.Fatalf("setup: read did not settle the covered mail: %v", got)
	}
	write(map[string]any{"type": "task_started", "turn_id": "recovered"})
	write(map[string]any{"type": "task_complete", "turn_id": "recovered", "duration_ms": 9000, "last_agent_message": "fixture success"})
	if !wait(true) {
		t.Error("successful turn after recipient read did not clear the usage-limit hold")
	}
	f.send(t, core.MsgRequest, 2)
}
