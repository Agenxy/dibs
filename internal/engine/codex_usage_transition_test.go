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
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

// Terminal metadata arrives through the real bound rollout watcher. The
// barrier checks the folded report, not the projection under test: a stale
// projection must fail assertions, not be mistaken for missing observation.
func TestUsageCauseTransitionsReplaceAllCurrentViews(t *testing.T) {
	for _, tc := range []struct{ first, next string }{
		{"usage_limit_exceeded", "cyber_policy"},
		{"cyber_policy", "usage_limit_exceeded"},
	} {
		t.Run(tc.first+"-to-"+tc.next, func(t *testing.T) {
			f := newCauseTransitionFixture(t)
			firstAt := observeTransitionCause(t, f, "first", tc.first, time.Time{})
			older := harnessenv.ReadRecentWakeTurn(f.ctx, testcodexipc.Thread, time.Now())
			var watch *senderWakeWatch
			if _, err := f.e.query(f.ctx, func() core.Result {
				watch = f.e.senderWakeWatches["worker"]
				return nil
			}); err != nil || watch == nil {
				t.Fatal("setup: no current terminal watcher:", err)
			}
			var id uint64
			if tc.first == "usage_limit_exceeded" {
				id = transitionPendingMail(t, f)
				waitUsageReceipt(t, f, id, "held")
			}
			observeTransitionCause(t, f, "next", tc.next, firstAt)
			if id == 0 {
				id = transitionPendingMail(t, f)
				waitUsageReceipt(t, f, id, "held")
			}
			views := causeTransitionViews(t, f, id)
			for name, view := range views {
				assertTransitionCause(t, name, view, tc.next)
			}
			// A delayed callback carrying the first real observation cannot
			// restore its quota view or retire the newer quota episode.
			f.e.observeSenderWake(f.ctx, "worker", watch, older)
			for name, view := range causeTransitionViews(t, f, id) {
				assertTransitionCause(t, "after stale callback "+name, view, tc.next)
			}
			if n := len(f.ipc.Inputs()); n != 1 {
				t.Errorf("terminal cause observation/projection submitted %d app inputs; want only setup's one", n)
			}
		})
	}
}

func newCauseTransitionFixture(t *testing.T) usageCheckFixture {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DIBS_DIR", t.TempDir())
	t.Setenv("DIBS_NOTIFY", "off")
	t.Setenv("DIBS_TEST_FORBID_APP_OPEN", "1")
	f := newAcceptedContactFixture(t)
	if _, err := f.e.GrantRole(f.ctx, "sender", core.RoleCoordinator); err != nil {
		t.Fatal("setup: grant diagnostics role:", err)
	}
	dir := filepath.Join(os.Getenv("CODEX_HOME"), "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-cause-"+testcodexipc.Thread+".jsonl")
	file, err := os.Create(path)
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
	f.send(t, core.MsgRequest, 1)
	return usageCheckFixture{acceptedContactFixture: f, path: path, write: write}
}

func observeTransitionCause(t *testing.T, f usageCheckFixture, turn, code string, prior time.Time) time.Time {
	t.Helper()
	f.write(map[string]any{"type": "task_started", "turn_id": turn})
	f.write(map[string]any{
		"type": "task_complete", "turn_id": turn, "last_agent_message": nil,
		"error": map[string]any{"codex_error_info": code, "message": "try again at Jan 1st, 2028 1:00 AM."},
	})
	want := core.CodexTurnError
	if code == "cyber_policy" {
		want = core.CodexTurnModelRefusal
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		res, err := f.e.query(f.ctx, func() core.Result {
			r := f.e.codexTurnReport(f.e.state.Agents["worker"])
			if r != nil && r.Outcome == want && r.CompletedAt.After(prior) {
				return core.Result{"at": r.CompletedAt, "refusal": r.RefusalCause}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if at, ok := res["at"].(time.Time); ok {
			if code == "cyber_policy" && res["refusal"] != "cyber_policy" {
				t.Fatal("setup: terminal report lost typed refusal:", res)
			}
			return at
		}
		if time.Now().After(deadline) {
			t.Fatal("setup: bound terminal observer did not record", code)
		}
		<-time.After(10 * time.Millisecond)
	}
}

func transitionPendingMail(t *testing.T, f usageCheckFixture) uint64 {
	t.Helper()
	r := f.senderWakeOp(t, &core.Op{
		Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgRequest, Body: "cause transition fixture",
	})
	return r["msg_serial"].(uint64)
}

func causeTransitionViews(t *testing.T, f usageCheckFixture, id uint64) map[string]core.Result {
	t.Helper()
	board, err := f.e.Board(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	views := map[string]core.Result{}
	for _, row := range board["agents"].([]map[string]any) {
		if row["id"] == "worker" {
			views["board"], _ = row["queue_wake"].(core.Result)
		}
	}
	read, err := f.e.ReadMail(f.ctx, f.sender, id, false)
	if err != nil {
		t.Fatal(err)
	}
	views["read_mail"], _ = read["queue_wake"].(core.Result)
	diag, err := f.e.DiagnoseWake(f.ctx, f.sender, "worker")
	if err != nil {
		t.Fatal(err)
	}
	views["diagnose_wake"], _ = diag["last_queue_observation"].(core.Result)
	return views
}

func assertTransitionCause(t *testing.T, name string, view core.Result, code string) {
	t.Helper()
	raw, err := json.Marshal(view)
	if err != nil || view == nil {
		t.Errorf("%s has no usable current view: %v %v", name, view, err)
		return
	}
	if code == "cyber_policy" {
		if view["cause"] != "cyber_policy" || strings.Contains(strings.ToLower(string(raw)), "usage") || view["usage_wake"] == "held" {
			t.Errorf("%s kept quota wording after a newer model refusal: %s", name, raw)
		}
		if name == "read_mail" && (view["scope"] != "agent" || view["native_delivery"] != nil || view["admission"] != nil) {
			t.Errorf("unoffered mail borrowed another input's acceptance instead of agent-wide refusal context: %s", raw)
		}
		return
	}
	if view["cause"] != "usage_limit" || view["usage_wake"] != "held" || strings.Contains(string(raw), "cyber_policy") {
		t.Errorf("%s kept refusal wording after a newer usage limit: %s", name, raw)
	}
}
