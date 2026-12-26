// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// macOS dates a write from a kernel clock that can sit a few hundred
// nanoseconds ahead of the clock a process reads afterwards. Refusing every
// file "from the future" therefore dropped a rollout that had just been
// written, in more than a quarter of immediate reads on one laptop.
func TestRolloutWrittenJustNowIsNotFromTheFuture(t *testing.T) {
	const thread = "019ffe52-0eaf-7f60-81cc-6ab1298d76ed"
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	dir := filepath.Join(home, "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-clock-"+thread+".jsonl")
	now := time.Now()
	row := `{"type":"session_meta","payload":{"id":"` + thread + `"}}` + "\n" +
		`{"type":"event_msg","timestamp":"` + now.Add(-time.Second).UTC().Format(time.RFC3339Nano) +
		`","payload":{"type":"task_started","turn_id":"current"}}` + "\n"
	if err := os.WriteFile(path, []byte(row), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		ahead time.Duration
		found bool
	}{
		{"past", -time.Second, true},
		{"clock skew", 600 * time.Nanosecond, true},
		{"limit", rolloutClockSkew, true},
		{"future", rolloutClockSkew + time.Microsecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stamp := now.Add(tc.ahead)
			if err := os.Chtimes(path, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			turn := ReadWakeTurn(thread, now)
			if (turn.ID == "current") != tc.found {
				t.Fatalf("snapshot: %+v", turn)
			}
			recent := RecentCodexRolloutActivity(thread, now, time.Minute)
			if (recent.State == TurnInProgress) != tc.found {
				t.Fatalf("recent activity: %+v", recent)
			}
			// Consumers refuse evidence dated after their own clock.
			if turn.ObservedAt.After(now) || recent.ObservedAt.After(now) {
				t.Fatalf("evidence dated after the read: %v, %v, read at %v", turn.ObservedAt, recent.ObservedAt, now)
			}
		})
	}
}
