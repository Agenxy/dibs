// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The daemon asks for an app session once per waiting seat every thirty
// seconds, and the app's records run to hundreds of megabytes. Repeating a
// lookup over unchanged records must parse nothing, whichever lookup asks,
// and a changed, archived or removed record must still be seen at once.
func TestClaudeLookupsParseARecordOnlyWhenItChanges(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	const (
		first  = "11111111-2222-4333-8444-555555555555"
		second = "66666666-7777-4888-8999-aaaaaaaaaaaa"
		third  = "bbbbbbbb-cccc-4ddd-8eee-ffffffffffff"
	)
	writeClaudeRecord(t, home, "local_one", first, false)
	writeClaudeRecord(t, home, "local_two", second, false)
	parsed := 0
	parseClaudeRecord = func(f string) (claudeRecord, bool) { parsed++; return readClaudeRecord(f) }
	t.Cleanup(func() { parseClaudeRecord = readClaudeRecord })

	find := func(cli, want string) {
		t.Helper()
		if got, _ := ClaudeAppSessionNow("", cli); got != want {
			t.Fatalf("session %s resolved to %q, want %q", cli, got, want)
		}
	}
	find(first, "local_one")
	if parsed != 2 {
		t.Fatalf("setup: the first lookup parsed %d records, want both", parsed)
	}
	for range 5 {
		find(second, "local_two")
		find(third, "")
		ClaudeLineages()
	}
	if parsed != 2 {
		t.Fatalf("unchanged records were parsed again: %d parses, want 2", parsed)
	}

	// A resume replaces the id in place. Only that record is read again.
	writeClaudeRecord(t, home, "local_one", third, false)
	touchClaudeRecord(t, home, "local_one")
	find(third, "local_one")
	find(first, "")
	if parsed != 3 {
		t.Fatalf("one changed record cost %d parses, want 1", parsed-2)
	}
	writeClaudeRecord(t, home, "local_one", third, true)
	touchClaudeRecord(t, home, "local_one")
	find(third, "")
	if err := os.Remove(claudeRecordFile(t, home, "local_two")); err != nil {
		t.Fatal(err)
	}
	find(second, "")
}

// A record caught mid-write must not be remembered as unusable: the app can
// finish it with the same size inside one timestamp tick.
func TestAnUnreadableClaudeRecordIsLookedAtAgain(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	const cli = "11111111-2222-4333-8444-555555555555"
	writeClaudeRecord(t, home, "local_one", cli, false)
	readable := false
	parseClaudeRecord = func(f string) (claudeRecord, bool) {
		if !readable {
			return claudeRecord{}, false
		}
		return readClaudeRecord(f)
	}
	t.Cleanup(func() { parseClaudeRecord = readClaudeRecord })
	if got, _ := ClaudeAppSessionNow("", cli); got != "" {
		t.Fatalf("setup: an unreadable record resolved to %q", got)
	}
	readable = true
	if got, _ := ClaudeAppSessionNow("", cli); got != "local_one" {
		t.Fatalf("the record stayed unusable after it became readable: %q", got)
	}
}

func claudeRecordFile(t *testing.T, home, local string) string {
	t.Helper()
	found, _ := filepath.Glob(filepath.Join(home, "Library", "Application Support", "Claude",
		"claude-code-sessions", "*", "*", local+".json"))
	if len(found) != 1 {
		t.Fatalf("setup: %d files for %s", len(found), local)
	}
	return found[0]
}

// Move the timestamp explicitly, so the test does not depend on the clock tick.
func touchClaudeRecord(t *testing.T, home, local string) {
	t.Helper()
	f := claudeRecordFile(t, home, local)
	info, err := os.Stat(f)
	if err != nil {
		t.Fatal(err)
	}
	at := info.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(f, at, at); err != nil {
		t.Fatal(err)
	}
}
