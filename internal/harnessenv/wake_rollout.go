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
	rollout   os.FileInfo
}

const wakeTurnLookback = 8 * codexTurnTailBytes

// ReadWakeTurn reads bounded lifecycle metadata from the thread's checked
// rollout. Its normal tail may contain only activity from a long turn.
func ReadWakeTurn(thread string, now time.Time) WakeTurn {
	return readWakeTurn(thread, now, wakeTurnLookback)
}

func readWakeTurn(thread string, now time.Time, limit int64) WakeTurn {
	if !core.LooksLikeThreadID(thread) {
		return WakeTurn{}
	}
	for _, path := range codexTurnRollouts(codexHome(), thread) {
		if turn, found := readWakeRollout(path, thread, now, limit); found {
			return turn
		}
	}
	return WakeTurn{}
}

func readWakeRollout(path, thread string, now time.Time, limit int64) (WakeTurn, bool) {
	f, info := openCodexTurnRollout(path, thread)
	if f == nil {
		return WakeTurn{}, false
	}
	defer func() { _ = f.Close() }()
	changed := info.ModTime()
	if changed.After(now) {
		return WakeTurn{}, false
	}
	unknown := WakeTurn{TurnActivity: TurnActivity{State: TurnUnknown, ObservedAt: changed}, rollout: info}
	var prefix []byte
	floor := max(0, info.Size()-limit)
	for end := info.Size(); end > floor; {
		start := max(floor, end-codexTurnTailBytes)
		chunk := make([]byte, end-start+int64(len(prefix)))
		if _, err := f.ReadAt(chunk[:end-start], start); err != nil {
			return unknown, true
		}
		copy(chunk[end-start:], prefix)
		prefix, chunk = splitWakeRolloutChunk(chunk, start == 0)
		if turn := wakeTurnInTail(chunk, changed, now); turn.State != TurnUnknown {
			turn.rollout = info
			return turn, true
		}
		end = start
	}
	return unknown, true
}

// A chunk can begin in the middle of a record. Carry that record into the
// previous chunk so the lifecycle at a read boundary is still considered.
func splitWakeRolloutChunk(chunk []byte, fromBeginning bool) (prefix, complete []byte) {
	if fromBeginning {
		return nil, chunk
	}
	if end := bytes.IndexByte(chunk, '\n'); end >= 0 {
		return chunk[:end+1], chunk[end+1:]
	}
	return chunk, nil
}

func wakeTurnInTail(tail []byte, changed, now time.Time) WakeTurn {
	turn := WakeTurn{TurnActivity: TurnActivity{State: TurnUnknown, ObservedAt: changed}}
	if end := bytes.LastIndexByte(tail, '\n'); end >= 0 {
		tail = tail[:end]
	} else {
		return turn
	}
	for line := range bytes.SplitSeq(tail, []byte{'\n'}) {
		if !bytes.Contains(line, []byte(`"event_msg"`)) {
			continue
		}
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
	turn := ReadWakeTurn(thread, time.Now())
	observe(turn)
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
			refresh := refreshRolloutWatch(event, thread)
			if refresh {
				if err := attachWakeRollout(w, thread, dirs); err != nil {
					return err
				}
			}
			turn = readWakeTurnChange(thread, turn, refresh)
			observe(turn)
		}
	}
}

// Each ordinary append needs only the normal tail once a turn is known.
func readWakeTurnChange(thread string, previous WakeTurn, refresh bool) WakeTurn {
	now := time.Now()
	if refresh || previous.State != TurnInProgress {
		return ReadWakeTurn(thread, now)
	}
	next := readWakeTurn(thread, now, codexTurnTailBytes)
	if next.rollout == nil || previous.rollout == nil || !os.SameFile(next.rollout, previous.rollout) ||
		next.rollout.Size() < previous.rollout.Size() {
		return ReadWakeTurn(thread, now)
	}
	if next.State == TurnUnknown {
		// The same appending file may have moved past the start row.
		next.State, next.ID, next.StartedAt = previous.State, previous.ID, previous.StartedAt
	} else if next.ID == previous.ID && next.StartedAt.IsZero() {
		next.StartedAt = previous.StartedAt
	}
	return next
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
