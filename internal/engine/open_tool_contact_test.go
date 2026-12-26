// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

// The send and sweep are real; only the desktop/IPC edges belong to the
// accepted-contact fixture. No live rollout, queue or app is touched.
func TestOpenToolSilentForHoursDefersContact(t *testing.T) {
	verifyOpenToolContact(t, "running")
}

func TestOpenToolContactStillEscalatesWithoutLiveCall(t *testing.T) {
	for _, scenario := range []string{"restarted", "quit", "unknown", "stale-process", "aborted", "failed", "closed", "no-call"} {
		t.Run(scenario, func(t *testing.T) { verifyOpenToolContact(t, scenario) })
	}
}

func verifyOpenToolContact(t *testing.T, scenario string) {
	t.Helper()
	now := time.Now().UTC()
	started, called := now.Add(-23*time.Hour), now.Add(-6*time.Hour)
	observed := make(chan struct{}, 1)
	prior := wakeAppLifetimeProbe.Load()
	wakeAppLifetimeProbe.Store(func() harnessenv.WakeAppLifetime {
		app := harnessenv.WakeAppLifetime{Known: true, StartedAt: started.Add(-time.Hour), ObservedAt: time.Now()}
		switch scenario {
		case "restarted":
			app.StartedAt = called.Add(time.Hour)
		case "quit":
			app.StartedAt = time.Time{}
		case "unknown":
			app = harnessenv.WakeAppLifetime{}
		case "stale-process":
			app.ObservedAt = now.Add(-5 * time.Minute)
		}
		select {
		case observed <- struct{}{}:
		default:
		}
		return app
	})
	t.Cleanup(func() { wakeAppLifetimeProbe.Store(prior) })
	f := newAcceptedContactFixture(t)
	select {
	case <-observed:
	case <-time.After(5 * time.Second):
		t.Fatal("setup: production app watcher did not sample the process edge")
	}
	id, _ := f.send(t, core.MsgRequest, 1)
	watch := stopSenderWakeWatcher(t, f)
	path := writeOpenToolContactRollout(t, started, called, scenario)
	turn := harnessenv.ReadWakeTurn(testcodexipc.Thread, time.Now())
	if (scenario != "aborted" && scenario != "failed" && turn.State != harnessenv.TurnInProgress) ||
		(scenario != "aborted" && !turn.StartedAt.Equal(started)) || !turn.ObservedAt.Equal(called) {
		t.Fatalf("setup: stale running rollout not established: %+v (%s)", turn, path)
	}
	f.e.observeSenderWake(f.ctx, "worker", watch, turn)
	_, err := f.e.query(f.ctx, func() core.Result {
		f.e.acceptedContacts["worker"].items[id] = now.Add(-acceptedContactTestBound - time.Minute)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scenario != "running" {
		if got := f.sweep(t, time.Now(), id); got["contacts"] != 1 || got["pending"] != true || got["consumed"] != false {
			t.Fatalf("missing or interrupted call evidence suppressed the human contact: %v", got)
		}
		return
	}
	if got := f.sweep(t, time.Now(), id); got["contacts"] != 0 || got["pending"] != true || got["consumed"] != false {
		t.Fatalf("a silent open tool call produced a false human contact: %v", got)
	}
	view, err := f.e.Inbox(f.ctx, f.sender)
	note, _ := json.Marshal(view)
	if err != nil || !strings.Contains(string(note), "queued behind a running turn since "+started.Format(time.RFC3339Nano)) {
		t.Fatalf("sender lost the running-turn queue state: %s / %v", note, err)
	}
	if strings.Contains(string(note), "PRIVATE-CALL-CONTENT") {
		t.Fatal("tool contents leaked into the sender receipt")
	}
	for _, state := range []string{harnessenv.TurnUnknown, harnessenv.TurnInProgress, harnessenv.TurnBetween} {
		result, err := f.e.query(f.ctx, func() core.Result {
			f.e.wakers.mu.Lock()
			f.e.wakers.noteAppBoardTurnLocked("worker", watch.fence,
				harnessenv.TurnActivity{State: state, ObservedAt: time.Now()}, started)
			f.e.wakers.mu.Unlock()
			observed := f.e.retainedQueueTurn(f.e.state.Agents["worker"])
			return core.Result{"open": !observed.OpenToolCallAt.IsZero()}
		})
		if err != nil || result["open"] != (state != harnessenv.TurnBetween) {
			t.Fatalf("newer bounded-board evidence lost open-call proof or overrode a terminal: %s %v / %v", state, result, err)
		}
	}
}

func writeOpenToolContactRollout(t *testing.T, started, called time.Time, scenario string) string {
	t.Helper()
	dir := filepath.Join(os.Getenv("CODEX_HOME"), "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-open-call-"+testcodexipc.Thread+".jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(f)
	rows := []map[string]any{
		{"type": "session_meta", "payload": map[string]any{"id": testcodexipc.Thread}},
		{"type": "event_msg", "timestamp": started, "payload": map[string]any{"type": "task_started", "turn_id": "long-turn"}},
		{"type": "response_item", "timestamp": called, "payload": map[string]any{
			"type": "function_call", "call_id": "long-call", "name": "fixture", "arguments": "PRIVATE-CALL-CONTENT",
		}},
	}
	if scenario == "no-call" {
		rows = rows[:2]
	}
	switch scenario {
	case "closed":
		rows = append(rows, map[string]any{
			"type": "response_item", "timestamp": called,
			"payload": map[string]any{"type": "function_call_output", "call_id": "long-call", "output": "PRIVATE-RESULT"},
		})
	case "aborted", "failed":
		kind := "turn_aborted"
		if scenario == "failed" {
			kind = "task_complete"
		}
		rows = append(rows, map[string]any{
			"type": "event_msg", "timestamp": called,
			"payload": map[string]any{"type": kind, "turn_id": "long-turn", "error": map[string]any{"codex_error_info": "other"}},
		})
	}
	for _, row := range rows {
		if err := enc.Encode(row); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, called, called); err != nil {
		t.Fatal(fmt.Errorf("date synthetic rollout: %w", err))
	}
	return path
}
