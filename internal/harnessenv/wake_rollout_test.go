// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFreshWakeWatchFindsLastLifecycleBeyondTail(t *testing.T) {
	const thread = "019ffe52-0eaf-7f60-81cc-6ab1298d76ec"
	const turnID = "has-been-running-for-hours"
	for _, tc := range []struct {
		name     string
		trailing int
		complete bool
		state    string
	}{
		{name: "running", trailing: 2 * codexTurnTailBytes, state: TurnInProgress},
		{name: "completed", trailing: 2 * codexTurnTailBytes, complete: true, state: TurnBetween},
		{name: "outside-budget", trailing: 9 * codexTurnTailBytes, state: TurnUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("CODEX_HOME", home)
			dir := filepath.Join(home, "sessions")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			f, err := os.Create(filepath.Join(dir, "rollout-watch-"+thread+".jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = f.Close() }()
			started := time.Now().UTC().Add(-4 * time.Hour)
			write := json.NewEncoder(f)
			writeRow := func(kind string, at time.Time, payload map[string]string) {
				t.Helper()
				if err := write.Encode(map[string]any{"type": kind, "timestamp": at, "payload": payload}); err != nil {
					t.Fatal(err)
				}
			}
			writeRow("session_meta", started, map[string]string{"id": thread})
			writeRow("event_msg", started, map[string]string{"type": "task_started", "turn_id": turnID})
			if tc.complete {
				writeRow("event_msg", started.Add(time.Hour), map[string]string{"type": "task_complete", "turn_id": turnID})
			}
			padding := strings.Repeat("x", 40<<10)
			for n := 0; n <= tc.trailing; n += len(padding) {
				writeRow("response_item", time.Now(), map[string]string{"type": "message", "text": padding})
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var initial WakeTurn
			if err := WatchWakeTurn(ctx, thread, func(turn WakeTurn) { initial = turn; cancel() }); err != nil {
				t.Fatal(err)
			}
			if initial.State != tc.state || initial.ObservedAt.IsZero() {
				t.Fatalf("fresh watch got %+v, want %s after %d bytes of activity", initial, tc.state, tc.trailing)
			}
			if tc.state == TurnInProgress && (!initial.StartedAt.Equal(started) || initial.ID != turnID) {
				t.Fatalf("fresh watch lost original turn date or ID: %+v, started %s", initial, started)
			}
		})
	}
}
