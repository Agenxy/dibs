// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/fsnotify/fsnotify"
)

const (
	wakeTurnLookback  = 1 << 30
	maxWakeTurnRecord = 1 << 20
)

// WakeTurn is bounded rollout metadata for one verified thread.
type WakeTurn struct {
	TurnActivity
	ID        string
	StartedAt time.Time
}

// ReadWakeTurn takes a one-off snapshot. Long-lived observers use the append
// cursor so they do not have to rediscover the same turn for every write.
func ReadWakeTurn(thread string, now time.Time) WakeTurn {
	return findWakeRollout(context.Background(), thread, now).turn
}

type wakeRolloutCursor struct {
	path    string
	info    os.FileInfo
	offset  int64
	turn    WakeTurn
	pending wakeRolloutLine
}

func findWakeRollout(ctx context.Context, thread string, now time.Time) wakeRolloutCursor {
	if !core.LooksLikeThreadID(thread) {
		return wakeRolloutCursor{}
	}
	for _, path := range codexTurnRollouts(codexHome(), thread) {
		if cursor, found := openWakeCursor(ctx, path, thread, now); found {
			return cursor
		}
	}
	return wakeRolloutCursor{}
}

func openWakeCursor(ctx context.Context, path, thread string, now time.Time) (wakeRolloutCursor, bool) {
	f, info := openCodexTurnRollout(path, thread)
	if f == nil {
		return wakeRolloutCursor{}, false
	}
	defer func() { _ = f.Close() }()
	if info.ModTime().After(now) {
		return wakeRolloutCursor{}, false
	}
	turn, pending := scanWakeRollout(ctx, f, info.Size(), wakeTurnLookback, now)
	turn.ObservedAt = info.ModTime()
	return wakeRolloutCursor{path: path, info: info, offset: info.Size(), turn: turn, pending: pending}, true
}

// Long turns may have tens of MiB of activity after their start. Scan a
// verified snapshot backward once while retaining only a bounded record
// fragment at a chunk boundary. Only lifecycle metadata is returned.
func scanWakeRollout(ctx context.Context, f io.ReaderAt, size, limit int64, now time.Time) (WakeTurn, wakeRolloutLine) {
	reverse := reverseWakeRollout{turn: WakeTurn{TurnActivity: TurnActivity{State: TurnUnknown}}}
	floor := max(int64(0), size-limit)
	buf := make([]byte, min(size, codexTurnTailBytes))
	for end := size; end > floor && ctx.Err() == nil; {
		start := max(floor, end-int64(len(buf)))
		chunk := buf[:end-start]
		if _, err := f.ReadAt(chunk, start); err != nil {
			return WakeTurn{}, wakeRolloutLine{skipped: true}
		}
		if reverse.scan(chunk, now) {
			return reverse.turn, reverse.pending
		}
		end = start
	}
	if floor == 0 && ctx.Err() == nil {
		reverse.visit(nil, now)
	} else if !reverse.completeLine {
		reverse.pending = wakeRolloutLine{skipped: true}
	}
	return reverse.turn, reverse.pending
}

type reverseWakeRollout struct {
	turn           WakeTurn
	carry, pending wakeRolloutLine
	completeLine   bool
}

func (r *reverseWakeRollout) scan(chunk []byte, now time.Time) bool {
	for {
		end := bytes.LastIndexByte(chunk, '\n')
		if end < 0 {
			r.carry.prepend(chunk)
			return false
		}
		if r.visit(chunk[end+1:], now) {
			return true
		}
		chunk = chunk[:end]
	}
}

func (r *reverseWakeRollout) visit(prefix []byte, now time.Time) bool {
	switch {
	case !r.completeLine:
		// The bytes following the final newline belong to a record that
		// has not yet been committed. Pass that fragment to the append path.
		r.carry.prepend(prefix)
		r.pending, r.completeLine = r.carry, true
	default:
		row, ok := decodeWakeLifecycle(r.carry.withPrefix(prefix), now)
		if ok && r.track(row) {
			return true
		}
	}
	r.carry = wakeRolloutLine{}
	return false
}

func (r *reverseWakeRollout) track(row codexTurnRecord) bool {
	if r.turn.State == TurnBetween {
		if row.Payload.TurnID == r.turn.ID && wakeLifecycleStarts(row) {
			r.turn.StartedAt = row.Timestamp
		}
		return true
	}
	r.turn.apply(row)
	// A completed turn can supply its start date too if its preceding
	// lifecycle record is available.
	return r.turn.State == TurnInProgress
}

type wakeRolloutLine struct {
	data    []byte
	skipped bool
}

func (l *wakeRolloutLine) prepend(b []byte) {
	if l.skipped || len(b)+len(l.data) > maxWakeTurnRecord {
		*l = wakeRolloutLine{skipped: true}
		return
	}
	if len(b) != 0 {
		l.data = append(bytes.Clone(b), l.data...)
	}
}

func (l wakeRolloutLine) withPrefix(b []byte) []byte {
	if l.skipped || len(b)+len(l.data) > maxWakeTurnRecord {
		return nil
	}
	if len(l.data) == 0 {
		return b
	}
	return append(bytes.Clone(b), l.data...)
}

func (l *wakeRolloutLine) append(b []byte) {
	if l.skipped || len(l.data)+len(b) > maxWakeTurnRecord {
		*l = wakeRolloutLine{skipped: true}
		return
	}
	l.data = append(l.data, b...)
}

func (c *wakeRolloutCursor) update(ctx context.Context, thread string, refresh bool) {
	now := time.Now()
	if refresh || c.path == "" || !c.readAppend(ctx, now) {
		*c = findWakeRollout(ctx, thread, now)
	}
}

func (c *wakeRolloutCursor) readAppend(ctx context.Context, now time.Time) bool {
	// #nosec G304 -- path was opened and validated for the bound thread by openWakeCursor.
	f, err := os.Open(c.path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !os.SameFile(c.info, info) || info.Size() < c.offset {
		return false
	}
	if info.Size() == c.offset && !info.ModTime().Equal(c.info.ModTime()) {
		return false // a same-size rewrite may have replaced a lifecycle row
	}
	if ctx.Err() != nil || info.ModTime().After(now) {
		return true
	}
	if !c.advance(ctx, f, info.Size(), now) {
		return false
	}
	c.info = info
	c.turn.ObservedAt = info.ModTime()
	return true
}

func (c *wakeRolloutCursor) advance(ctx context.Context, f io.ReaderAt, size int64, now time.Time) bool {
	buf := make([]byte, min(size-c.offset, codexTurnTailBytes))
	for c.offset < size && ctx.Err() == nil {
		data := buf[:min(size-c.offset, int64(len(buf)))]
		if _, err := f.ReadAt(data, c.offset); err != nil {
			return false
		}
		c.foldAppend(data, now)
		c.offset += int64(len(data))
	}
	return c.offset == size
}

func (c *wakeRolloutCursor) foldAppend(chunk []byte, now time.Time) {
	for len(chunk) > 0 {
		line, rest, found := bytes.Cut(chunk, []byte{'\n'})
		if !found {
			c.pending.append(line)
			return
		}
		if len(c.pending.data) != 0 || c.pending.skipped {
			c.pending.append(line)
			line, c.pending = c.pending.data, wakeRolloutLine{}
		}
		if row, ok := decodeWakeLifecycle(line, now); ok {
			c.turn.apply(row)
		}
		chunk = rest
	}
}

func decodeWakeLifecycle(line []byte, now time.Time) (codexTurnRecord, bool) {
	var row codexTurnRecord
	if !bytes.Contains(line, []byte(`"event_msg"`)) ||
		json.Unmarshal(line, &row) != nil || row.Type != "event_msg" || row.Payload.TurnID == "" ||
		row.Timestamp.IsZero() || row.Timestamp.After(now) {
		return row, false
	}
	switch row.Payload.Type {
	case "task_started", "turn_started", "task_complete", "turn_completed":
		return row, true
	default:
		return row, false
	}
}

func wakeLifecycleStarts(row codexTurnRecord) bool {
	return row.Payload.Type == "task_started" || row.Payload.Type == "turn_started"
}

func (turn *WakeTurn) apply(row codexTurnRecord) {
	if wakeLifecycleStarts(row) {
		turn.ID, turn.StartedAt, turn.State = row.Payload.TurnID, row.Timestamp, TurnInProgress
		return
	}
	if turn.ID != row.Payload.TurnID {
		turn.StartedAt = time.Time{}
	}
	turn.ID, turn.State = row.Payload.TurnID, TurnBetween
}

// WatchWakeTurn observes the current rollout, then processes appends from
// its previous offset. Missing rollouts are watched via their closest parent
// until Codex creates them. There is no periodic probe.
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
	cursor := findWakeRollout(ctx, thread, time.Now())
	observe(cursor.turn)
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
			refresh := refreshRolloutWatch(event, thread, cursor.path)
			if refresh {
				if err := attachWakeRollout(w, thread, dirs); err != nil {
					return err
				}
			}
			cursor.update(ctx, thread, refresh)
			observe(cursor.turn)
		}
	}
}

func refreshRolloutWatch(event fsnotify.Event, thread, current string) bool {
	return event.Op&(fsnotify.Create|fsnotify.Rename|fsnotify.Remove) != 0 ||
		!codexTurnRolloutName(filepath.Base(event.Name), thread) || (current != "" && event.Name != current)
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
