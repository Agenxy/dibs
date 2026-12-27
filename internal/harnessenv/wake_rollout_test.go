// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestWakeTurnReportsTerminalRefusalsFromRollout(t *testing.T) {
	const thread = "019ffe52-0eaf-7f60-81cc-6ab1298d76ec"
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	dir := filepath.Join(home, "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	end := start.Add(210096 * time.Millisecond)
	rows := []map[string]any{
		{"type": "session_meta", "payload": map[string]any{"id": thread}},
		{"type": "event_msg", "timestamp": start, "payload": map[string]any{"type": "task_started", "turn_id": "refused"}},
		{"type": "event_msg", "timestamp": end, "payload": map[string]any{
			"type": "task_complete", "turn_id": "refused", "duration_ms": 210096, "last_agent_message": nil,
			"error": map[string]any{"codex_error_info": "cyber_policy"},
		}},
	}
	f, err := os.Create(filepath.Join(dir, "rollout-refusal-"+thread+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(f)
	for _, row := range rows {
		if err := enc.Encode(row); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	turn := ReadWakeTurn(thread, time.Now())
	if turn.State != TurnBetween || turn.ID != "refused" || !turn.StartedAt.Equal(start) {
		t.Fatalf("setup: expected the identified terminal turn: %+v", turn)
	}
	observed := ObserveCodexTurns(thread, [2]CodexTurnReceipt{{ID: turn.ID, OfferedAt: start}})[0]
	if observed.Normal || observed.Outcome != core.CodexTurnModelRefusal {
		t.Fatalf("an explicit terminal refusal with no reply was misclassified: %+v", observed)
	}
	if got := turn.Completed[0]; got.Outcome != core.CodexTurnModelRefusal || !got.CompletedAt.Equal(end) || !got.StartedAt.Equal(start) {
		t.Fatalf("rollout snapshot lost terminal evidence: %+v", got)
	}
}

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
			if turn := ReadRecentWakeTurn(t.Context(), thread, time.Now()); turn.State != TurnUnknown || turn.ID != "" {
				t.Fatalf("startup observation read past its tail budget: %+v", turn)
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
	turn, pending, _ := scanWakeRollout(t.Context(), strings.NewReader(snapshot), int64(len(snapshot)), wakeTurnLookback, now, true)
	if turn.State != TurnInProgress {
		t.Fatalf("snapshot treated an incomplete record as a completion: %+v", turn)
	}
	c := wakeRolloutCursor{turn: turn, pending: pending, offset: int64(len(snapshot))}
	onlyNew := wakeAppendReader{offset: c.offset, tail: strings.NewReader(finish[half:])}
	if !c.advance(t.Context(), onlyNew, int64(len(start)+len(finish)), now, nil) {
		t.Fatal("append cursor tried to read bytes covered by the snapshot")
	}
	if c.turn.State != TurnBetween || c.turn.ID != "one" || !c.turn.StartedAt.Equal(now.Add(-time.Hour)) {
		t.Fatalf("append did not complete the original turn: %+v", c.turn)
	}

	before, _, _ := scanWakeRollout(t.Context(), strings.NewReader(start), int64(len(start)), int64(len(start))/2, now, true)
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
	cursor := findWakeRollout(t.Context(), thread, time.Now(), wakeTurnLookback)
	if cursor.turn.ID != "first" || cursor.offset <= 4096 {
		t.Fatalf("setup: expected the first rollout: %+v", cursor)
	}
	write(path, meta+row("truncated"))
	cursor.update(t.Context(), thread, false, nil)
	if cursor.turn.ID != "truncated" || cursor.offset >= 4096 {
		t.Fatalf("truncation kept the old cursor: %+v", cursor)
	}
	replacement := path + ".new"
	write(replacement, meta+row("replacement")+strings.Repeat("\n", 4096))
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	cursor.update(t.Context(), thread, false, nil)
	if cursor.turn.ID != "replacement" || cursor.offset <= 4096 {
		t.Fatalf("replacement appended to the old cursor: %+v", cursor)
	}
}

// The watcher dated its read before it looked at the file, then dropped every
// row stamped after that moment as "from the future" and moved its offset
// past them, so they were never read again. On Linux a file's mtime is coarse
// enough to sit before that moment even when the row was appended after it,
// which is when the guard that should have deferred the read did not fire. A
// refused turn lost its start and the stuck notice never came (three of the
// last four Linux CI runs). A row already in the file when it is examined is
// not from the future, whatever the clock said when the read began.
func TestWakeRolloutCursorKeepsRowsAppendedAfterTheReadBegan(t *testing.T) {
	const thread = "019ffe52-0eaf-7f60-81cc-6ab1298d76ed"
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	dir := filepath.Join(home, "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-late-"+thread+".jsonl")
	meta := `{"type":"session_meta","payload":{"id":"` + thread + `"}}` + "\n"
	row := func(kind, id string, at time.Time) string {
		return `{"type":"event_msg","timestamp":"` + at.UTC().Format(time.RFC3339Nano) +
			`","payload":{"type":"` + kind + `","turn_id":"` + id + `"}}` + "\n"
	}
	if err := os.WriteFile(path, []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	cursor := findWakeRollout(t.Context(), thread, time.Now(), wakeTurnLookback)
	if cursor.path != path {
		t.Fatalf("setup: expected a cursor on %s: %+v", path, cursor)
	}
	began := time.Now()
	started := began.Add(50 * time.Millisecond)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(row("task_started", "late", started)); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	// A coarse mtime that predates the start of the read, as Linux reports.
	if err := os.Chtimes(path, began.Add(-time.Millisecond), began.Add(-time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	for time.Now().Before(started.Add(time.Millisecond)) {
		<-time.After(time.Millisecond)
	}
	if !cursor.readAppend(t.Context(), began, nil) {
		t.Fatal("setup: the append read failed")
	}
	if cursor.turn.ID != "late" || !cursor.turn.StartedAt.Equal(started.UTC()) {
		t.Fatalf("a row appended after the read began was dropped: %+v", cursor.turn)
	}
}

// A watch opened while a turn runs must still know the failures before it.
// The daemon opens one when the app accepts a wake, so the new turn's start is
// often already in the file. Losing the earlier failures restarted the count
// at every wake, and a thread failing each turn never counted as stuck.
func TestWatchOpenedDuringATurnKeepsEarlierFailures(t *testing.T) {
	const thread = "019ffe52-0eaf-7f60-81cc-6ab1298d76ec"
	type event struct{ kind, id string }
	failed := func(id string) []event { return []event{{"task_started", id}, {"task_complete", id}} }
	for _, tc := range []struct {
		name   string
		before []event
		want   []string // completed turns, newest first
	}{
		{"two failures", append(failed("one"), failed("two")...), []string{"now", "two", "one"}},
		{"an interrupted turn ends the evidence", append(append(failed("one"), event{"turn_aborted", "two"}), failed("three")...), []string{"now", "three"}},
		{"no earlier turn", nil, []string{"now"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CODEX_HOME", t.TempDir())
			dir := filepath.Join(os.Getenv("CODEX_HOME"), "sessions")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			f, err := os.Create(filepath.Join(dir, "rollout-midturn-"+thread+".jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = f.Close() }()
			enc := json.NewEncoder(f)
			at := time.Now().UTC().Add(-time.Hour)
			write := func(ev event) {
				t.Helper()
				at = at.Add(time.Second)
				payload := map[string]any{"type": ev.kind, "turn_id": ev.id}
				if ev.kind == "task_complete" {
					payload["last_agent_message"], payload["error"] = nil, map[string]any{"codex_error_info": "usage_limit_exceeded"}
				}
				if err := enc.Encode(map[string]any{"type": "event_msg", "timestamp": at, "payload": payload}); err != nil {
					t.Fatal(err)
				}
			}
			if err := enc.Encode(map[string]any{"type": "session_meta", "payload": map[string]string{"id": thread}}); err != nil {
				t.Fatal(err)
			}
			for _, ev := range tc.before {
				write(ev)
			}
			write(event{"task_started", "now"})
			started := at

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			var first, last WakeTurn
			err = WatchWakeTurn(ctx, thread, func(turn WakeTurn) {
				if first.ID == "" {
					first = turn
					write(event{"task_complete", "now"})
				}
				if last = turn; turn.State == TurnBetween {
					cancel()
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			if first.State != TurnInProgress || first.ID != "now" || !first.StartedAt.Equal(started) {
				t.Fatalf("setup: the watch did not open during the running turn: %+v", first)
			}
			var got []string
			for _, c := range last.Completed {
				if c.ID == "" {
					continue
				}
				if !c.Failed() || c.StartedAt.IsZero() {
					t.Fatalf("a completed turn lost its outcome or start: %+v", c)
				}
				got = append(got, c.ID)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("completed turns = %v, want %v", got, tc.want)
			}
		})
	}
}
