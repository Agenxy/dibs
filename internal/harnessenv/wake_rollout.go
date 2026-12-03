// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/fsnotify/fsnotify"
)

// WakeTurn is bounded rollout metadata for one verified thread.
type WakeTurn struct {
	TurnActivity
	ID        string
	StartedAt time.Time
}

// ReadWakeTurn reads only the thread's checked rollout and returns metadata.
func ReadWakeTurn(thread string, now time.Time) WakeTurn {
	if !core.LooksLikeThreadID(thread) {
		return WakeTurn{}
	}
	for _, path := range codexTurnRollouts(codexHome(), thread) {
		info, err := os.Stat(path)
		if err != nil || info.ModTime().After(now) {
			continue
		}
		if tail := codexTurnTail(path, thread); len(tail) != 0 {
			return wakeTurnInTail(tail, info.ModTime(), now)
		}
	}
	return WakeTurn{}
}

func wakeTurnInTail(tail []byte, changed, now time.Time) WakeTurn {
	turn := WakeTurn{TurnActivity: TurnActivity{State: TurnUnknown, ObservedAt: changed}}
	if end := bytes.LastIndexByte(tail, '\n'); end >= 0 {
		tail = tail[:end]
	} else {
		return turn
	}
	for line := range bytes.SplitSeq(tail, []byte{'\n'}) {
		var row codexTurnRecord
		if json.Unmarshal(line, &row) != nil || row.Type != "event_msg" || row.Payload.TurnID == "" ||
			row.Timestamp.IsZero() || row.Timestamp.After(now) {
			continue
		}
		switch row.Payload.Type {
		case "task_started", "turn_started":
			turn.ID, turn.StartedAt, turn.State = row.Payload.TurnID, row.Timestamp, TurnInProgress
		case "task_complete", "turn_completed":
			if turn.ID != row.Payload.TurnID {
				turn.StartedAt = time.Time{}
			}
			turn.ID, turn.State = row.Payload.TurnID, TurnBetween
		}
	}
	return turn
}

// WatchWakeTurn makes an initial observation, then observes changes for this
// thread's possible rollout locations. Missing directories are watched via
// their closest parent until Codex creates them. There is no periodic probe.
func WatchWakeTurn(ctx context.Context, thread string, observe func(WakeTurn)) error {
	if !core.LooksLikeThreadID(thread) || codexHome() == "" {
		return nil
	}
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer func() { _ = w.Close() }()
	dirs := codexTurnDirectories(codexHome(), thread)
	if err := attachWakeRollout(w, thread, dirs); err != nil {
		return err
	}
	observe(ReadWakeTurn(thread, time.Now()))
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-w.Errors:
			return err
		case event, open := <-w.Events:
			if !open {
				return nil
			}
			if !relevantRolloutChange(event, thread, dirs) {
				continue
			}
			if refreshRolloutWatch(event, thread) {
				if err := attachWakeRollout(w, thread, dirs); err != nil {
					return err
				}
			}
			observe(ReadWakeTurn(thread, time.Now()))
		}
	}
}

func refreshRolloutWatch(event fsnotify.Event, thread string) bool {
	return event.Op&(fsnotify.Create|fsnotify.Rename|fsnotify.Remove) != 0 ||
		!codexTurnRolloutName(filepath.Base(event.Name), thread)
}

func relevantRolloutChange(event fsnotify.Event, thread string, dirs []string) bool {
	if event.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Rename|fsnotify.Remove) == 0 {
		return false
	}
	if codexTurnRolloutName(filepath.Base(event.Name), thread) {
		return true
	}
	return slices.ContainsFunc(dirs, func(dir string) bool {
		return dir == event.Name || strings.HasPrefix(dir, event.Name+string(filepath.Separator))
	})
}

func attachWakeRollout(w *fsnotify.Watcher, thread string, dirs []string) error {
	wanted := map[string]bool{}
	for _, path := range codexTurnRollouts(codexHome(), thread) {
		wanted[path] = true
	}
	if len(wanted) == 0 {
		wanted = rolloutParentDirs(dirs)
	}
	for _, path := range w.WatchList() {
		if wanted[path] {
			delete(wanted, path)
		} else {
			_ = w.Remove(path)
		}
	}
	for path := range wanted {
		if err := w.Add(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func rolloutParentDirs(dirs []string) map[string]bool {
	wanted := map[string]bool{}
	for _, dir := range dirs {
		for {
			info, err := os.Stat(dir)
			if err == nil && info.IsDir() {
				wanted[dir] = true
				break
			}
			parent := filepath.Dir(dir)
			if parent == dir || (err != nil && !os.IsNotExist(err)) {
				break
			}
			dir = parent
		}
	}
	return wanted
}
