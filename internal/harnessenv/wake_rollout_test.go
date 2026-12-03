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
		{name: "running-after-70MiB", trailing: 70 * codexTurnTailBytes, state: TurnInProgress},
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

func TestWakeRolloutCursorReadsOnlyAppendsAndCompletesPartialRecord(t *testing.T) {
	now := time.Now().UTC()
	stamp := now.Add(-time.Hour).Format(time.RFC3339Nano)
	start := `{"type":"event_msg","timestamp":"` + stamp + `","payload":{"type":"turn_started","turn_id":"one"}}` + "\n"
	finish := `{"type":"event_msg","timestamp":"` + stamp + `","payload":{"type":"turn_completed","turn_id":"one"}}` + "\n"
	half := len(finish) / 2
	snapshot := start + finish[:half]
	turn, pending := scanWakeRollout(t.Context(), strings.NewReader(snapshot), int64(len(snapshot)), wakeTurnLookback, now)
	if turn.State != TurnInProgress {
		t.Fatalf("snapshot treated an incomplete record as a completion: %+v", turn)
	}
	c := wakeRolloutCursor{turn: turn, pending: pending, offset: int64(len(snapshot))}
	onlyNew := wakeAppendReader{offset: c.offset, tail: strings.NewReader(finish[half:])}
	if !c.advance(t.Context(), onlyNew, int64(len(start)+len(finish)), now) {
		t.Fatal("append cursor tried to read bytes covered by the snapshot")
	}
	if c.turn.State != TurnBetween || c.turn.ID != "one" || !c.turn.StartedAt.Equal(now.Add(-time.Hour)) {
		t.Fatalf("append did not complete the original turn: %+v", c.turn)
	}

	before, _ := scanWakeRollout(t.Context(), strings.NewReader(start), int64(len(start)), int64(len(start))/2, now)
	if before.State != TurnUnknown {
		t.Fatalf("reverse scan crossed its budget to accept a partial lifecycle: %+v", before)
	}
}

type wakeAppendReader struct {
	offset int64
	tail   *strings.Reader
}

func (r wakeAppendReader) ReadAt(p []byte, offset int64) (int, error) {
	return r.tail.ReadAt(p, offset-r.offset)
}

func TestWakeRolloutCursorResetsWhenFileShrinksOrChangesIdentity(t *testing.T) {
	const thread = "019ffe52-0eaf-7f60-81cc-6ab1298d76ec"
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	dir := filepath.Join(home, "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-reset-"+thread+".jsonl")
	meta := `{"type":"session_meta","payload":{"id":"` + thread + `"}}` + "\n"
	stamp := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
	row := func(id string) string {
		return `{"type":"event_msg","timestamp":"` + stamp + `","payload":{"type":"task_started","turn_id":"` + id + `"}}` + "\n"
	}
	write := func(path, value string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(path, meta+row("first")+strings.Repeat("\n", 4096))
	cursor := findWakeRollout(t.Context(), thread, time.Now())
	if cursor.turn.ID != "first" || cursor.offset <= 4096 {
		t.Fatalf("setup: expected the first rollout: %+v", cursor)
	}
	write(path, meta+row("truncated"))
	cursor.update(t.Context(), thread, false)
	if cursor.turn.ID != "truncated" || cursor.offset >= 4096 {
		t.Fatalf("truncation kept the old cursor: %+v", cursor)
	}
	replacement := path + ".new"
	write(replacement, meta+row("replacement")+strings.Repeat("\n", 4096))
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	cursor.update(t.Context(), thread, false)
	if cursor.turn.ID != "replacement" || cursor.offset <= 4096 {
		t.Fatalf("replacement appended to the old cursor: %+v", cursor)
	}
}
