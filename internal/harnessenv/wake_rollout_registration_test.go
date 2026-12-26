// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

type rolloutRegistrationFixture struct {
	*fsnotify.Watcher
	beforeAdd func(string) error
}

func (w rolloutRegistrationFixture) Add(path string) error {
	if err := w.beforeAdd(path); err != nil {
		return err
	}
	return w.Watcher.Add(path)
}

func TestWakeRolloutRegistrationFollowsNewDirectoryBeforeFirstRecord(t *testing.T) {
	const thread = "a79f38c1-cb8c-4325-83fc-6c18720afac6"
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	sessions := filepath.Join(home, "sessions")
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = watcher.Close() }()
	made := false
	registration := rolloutRegistrationFixture{watcher, func(path string) error {
		if path != home || made {
			return nil
		}
		// Establish the child directory after the watcher chose its parent
		// but before the OS registered the watch on that parent inode.
		if err := os.Mkdir(sessions, 0o700); err != nil {
			t.Fatal(err)
		}
		made = true
		return nil
	}}
	dirs := codexTurnDirectories(home, thread)
	if err := attachWakeRollout(registration, thread, dirs); err != nil || !made {
		t.Fatalf("setup did not cross the first directory registration: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	cursor := followWakeRollout(ctx, thread)
	if cursor.path != "" {
		t.Fatal("setup: rollout unexpectedly existed during the initial scan")
	}

	file := filepath.Join(sessions, ".initial")
	if err := os.WriteFile(file, rolloutRegistrationRows(t, thread), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(file, filepath.Join(sessions, "rollout-initial-"+thread+".jsonl")); err != nil {
		t.Fatal(err)
	}

	for {
		select {
		case event := <-watcher.Events:
			if !relevantRolloutChange(event, thread, dirs) {
				continue
			}
			cursor.update(ctx, thread, refreshRolloutWatch(event, thread, cursor.path), func(WakeTurn) {})
			if cursor.turn.ID == "first-running-turn" {
				return
			}
		case err := <-watcher.Errors:
			t.Fatal(err)
		case <-ctx.Done():
			t.Fatalf("production registration missed the first rollout: watched %v", watcher.WatchList())
		}
	}
}

func rolloutRegistrationRows(t *testing.T, thread string) []byte {
	t.Helper()
	now := time.Now().Add(-time.Second)
	header := map[string]any{"type": "session_meta", "payload": map[string]any{"id": thread}}
	start := map[string]any{"type": "event_msg", "timestamp": now, "payload": map[string]any{
		"type": "task_started", "turn_id": "first-running-turn",
	}}
	var rows bytes.Buffer
	enc := json.NewEncoder(&rows)
	if err := enc.Encode(header); err != nil {
		t.Fatal(err)
	}
	if err := enc.Encode(start); err != nil {
		t.Fatal(err)
	}
	return rows.Bytes()
}

func TestWakeRolloutRegistrationSurvivesWrappedMissingDirectoryEntry(t *testing.T) {
	const thread = "a79f38c1-cb8c-4325-83fc-6c18720afac6"
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	sessions := filepath.Join(home, "sessions")
	if err := os.Mkdir(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = watcher.Close() }()
	raced := false
	registration := rolloutRegistrationFixture{watcher, func(path string) error {
		if path != sessions || raced {
			return nil
		}
		raced = true
		// kqueue's directory inventory can stat an entry during an atomic
		// rename and return a wrapped ENOENT from Add. The final rollout
		// already exists and can be watched on the next pass.
		final := filepath.Join(sessions, "rollout-initial-"+thread+".jsonl")
		if err := os.WriteFile(final, rolloutRegistrationRows(t, thread), 0o600); err != nil {
			t.Fatal(err)
		}
		return fmt.Errorf("temporary rollout: %w", os.ErrNotExist)
	}}
	if err := attachWakeRollout(registration, thread, codexTurnDirectories(home, thread)); err != nil || !raced {
		t.Fatalf("watch registration stopped during an atomic rename: %v", err)
	}
	turn := followWakeRollout(t.Context(), thread).turn
	if turn.ID != "first-running-turn" {
		t.Fatalf("the first rollout was lost after retrying registration: %+v", turn)
	}
}
