// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	AbortedAt time.Time
	// OpenToolCallAt is the newest unanswered call in this turn. No call
	// identity, argument or result is exposed beyond the bounded cursor.
	OpenToolCallAt time.Time
	Completed      [core.CodexTurnFailureThreshold]WakeTurnCompletion // newest first
}

// WakeTurnCompletion contains only the metadata needed to associate a terminal
// event with its start and, separately, with an exact delivery receipt.
type WakeTurnCompletion struct {
	ID          string
	StartedAt   time.Time
	CompletedAt time.Time
	Outcome     core.CodexTerminalOutcome
	// Cause names a failure no wake can fix (an exhausted account, or content
	// ChatGPT refuses), with the time the harness said to try again when it
	// gave one.
	Cause   CodexTurnCause
	RetryAt time.Time
}

// Failed reports a typed terminal failure.
func (c WakeTurnCompletion) Failed() bool {
	return c.Outcome == core.CodexTurnError || c.Outcome == core.CodexTurnModelRefusal
}

// ReadWakeTurn takes a one-off snapshot. Long-lived observers use the append
// cursor so they do not have to rediscover the same turn for every write.
func ReadWakeTurn(thread string, now time.Time) WakeTurn {
	return ReadWakeTurnContext(context.Background(), thread, now)
}

// ReadWakeTurnContext preserves the caller's deadline across both bounded
// metadata passes, including a very long running turn.
func ReadWakeTurnContext(ctx context.Context, thread string, now time.Time) WakeTurn {
	return findWakeRollout(ctx, thread, now, wakeTurnLookback).turn
}

// ReadRecentWakeTurn reads at most one tail chunk of lifecycle metadata for a
// thread. It does not search deeper for a turn whose start is outside the tail.
func ReadRecentWakeTurn(ctx context.Context, thread string, now time.Time) WakeTurn {
	return findWakeRollout(ctx, thread, now, codexTurnTailBytes).turn
}

type wakeRolloutCursor struct {
	path    string
	info    os.FileInfo
	offset  int64
	turn    WakeTurn
	pending wakeRolloutLine
	tools   wakeToolCalls
}

// rolloutClockSkew is how far a file's date may sit ahead of the clock read
// after it. macOS stamps a write from a kernel clock that runs up to a
// microsecond ahead of the one a process reads; the rest is margin.
const rolloutClockSkew = time.Millisecond

// rolloutObservedAt dates evidence read from a rollout, never later than the
// caller's clock, because consumers refuse evidence from the future. A file
// dated beyond the skew is from the future and is refused.
func rolloutObservedAt(modified, now time.Time) (time.Time, bool) {
	if !modified.After(now) {
		return modified, true
	}
	return now, modified.Sub(now) <= rolloutClockSkew
}

func findWakeRollout(ctx context.Context, thread string, now time.Time, limit int64) wakeRolloutCursor {
	return findWakeCursor(ctx, thread, now, limit, false)
}

// followWakeRollout opens the cursor a watcher keeps. Unlike a snapshot, the
// cursor's offset moves past whatever it reads, so it dates the read after
// examining the file: see readAppend.
func followWakeRollout(ctx context.Context, thread string) wakeRolloutCursor {
	return findWakeCursor(ctx, thread, time.Now(), wakeTurnLookback, true)
}

func findWakeCursor(ctx context.Context, thread string, now time.Time, limit int64, follow bool) wakeRolloutCursor {
	if ctx.Err() != nil || !core.LooksLikeThreadID(thread) {
		return wakeRolloutCursor{}
	}
	for _, path := range codexTurnRollouts(codexHome(), thread) {
		if cursor, found := openWakeCursor(ctx, path, thread, now, limit, follow); found {
			return cursor
		}
	}
	return wakeRolloutCursor{}
}

func openWakeCursor(
	ctx context.Context, path, thread string, now time.Time, limit int64, follow bool,
) (wakeRolloutCursor, bool) {
	f, info := openCodexTurnRollout(path, thread)
	if f == nil {
		return wakeRolloutCursor{}, false
	}
	defer func() { _ = f.Close() }()
	observed, ok := rolloutObservedAt(info.ModTime(), now)
	if !ok {
		return wakeRolloutCursor{}, false
	}
	if follow {
		now = laterTime(now, time.Now())
	}
	turn, pending, tools := scanWakeRollout(ctx, f, info.Size(), limit, now, follow)
	turn.ObservedAt = observed
	return wakeRolloutCursor{path: path, info: info, offset: info.Size(), turn: turn, pending: pending, tools: tools}, true
}

// Long turns may have tens of MiB of activity after their start. Scan a
// verified snapshot backward once while retaining only a bounded record
// fragment at a chunk boundary, then fold a running turn's call metadata.
// No call content leaves the reader. With history, a running turn also keeps
// the completed turns before it, as a cursor that watched them would.
func scanWakeRollout(
	ctx context.Context, f io.ReaderAt, size, limit int64, now time.Time, history bool,
) (WakeTurn, wakeRolloutLine, wakeToolCalls) {
	reverse := reverseWakeRollout{history: history, turn: WakeTurn{TurnActivity: TurnActivity{State: TurnUnknown}}}
	floor := max(int64(0), size-limit)
	buf := make([]byte, min(size, codexTurnTailBytes))
	boundedHistory := false
	for end := size; end > floor && ctx.Err() == nil; {
		start := max(floor, end-int64(len(buf)))
		chunk := buf[:end-start]
		if _, err := f.ReadAt(chunk, start); err != nil {
			return WakeTurn{}, wakeRolloutLine{skipped: true}, wakeToolCalls{unknown: true}
		}
		if reverse.scan(chunk, start, now) {
			return scanCurrentWakeTools(ctx, f, reverse, size, now)
		}
		if !boundedHistory && !reverse.turn.StartedAt.IsZero() {
			// A long latest turn still gets the normal lifecycle search.
			// Counting earlier failures may read one further chunk.
			floor = max(floor, start-int64(len(buf)))
			boundedHistory = true
		}
		end = start
	}
	if floor == 0 && ctx.Err() == nil {
		reverse.visit(nil, now)
	} else if !reverse.completeLine {
		reverse.pending = wakeRolloutLine{skipped: true}
	}
	return scanCurrentWakeTools(ctx, f, reverse, size, now)
}

type reverseWakeRollout struct {
	turn           WakeTurn
	carry, pending wakeRolloutLine
	completeLine   bool
	history        bool // keep looking for completed turns behind a running one
	running        bool // the newest lifecycle row started a turn
	completions    int
	startOffset    int64
}

func scanCurrentWakeTools(
	ctx context.Context, f io.ReaderAt, r reverseWakeRollout, size int64, now time.Time,
) (WakeTurn, wakeRolloutLine, wakeToolCalls) {
	if r.turn.State != TurnInProgress || r.turn.StartedAt.IsZero() {
		return r.turn, r.pending, wakeToolCalls{}
	}
	// Fold only the latest running turn forwards. Keeping every completed
	// call ID during a reverse scan would grow with the whole turn, while
	// dropping matched IDs would mistake a duplicate earlier call for open.
	// This second bounded pass retains only currently unanswered calls.
	c := wakeRolloutCursor{turn: r.turn, offset: r.startOffset}
	if !c.advance(ctx, f, size, now, nil) {
		return r.turn, r.pending, wakeToolCalls{unknown: true}
	}
	if len(c.pending.data) != 0 || c.pending.skipped {
		c.turn.OpenToolCallAt = time.Time{}
	}
	return c.turn, r.pending, c.tools
}

func (r *reverseWakeRollout) scan(chunk []byte, offset int64, now time.Time) bool {
	for {
		end := bytes.LastIndexByte(chunk, '\n')
		if end < 0 {
			r.carry.prepend(chunk)
			return false
		}
		located := r.running
		done := r.visit(chunk[end+1:], now)
		if r.running && !located {
			r.startOffset = offset + int64(end+1)
		}
		if done {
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
	if row.Payload.Type == "turn_aborted" {
		if r.completions == 0 && !r.running {
			r.turn.apply(row)
		}
		return true // an abort interrupts the streak of typed completions
	}
	if r.completions == 0 {
		return r.trackNewest(row)
	}
	current := &r.turn.Completed[r.completions-1]
	if wakeLifecycleStarts(row) {
		if row.Payload.TurnID != current.ID || row.Timestamp.After(current.CompletedAt) {
			return true // a different lifecycle boundary ends the evidence
		}
		current.StartedAt = row.Timestamp
		if r.completions == 1 && !r.running {
			r.turn.StartedAt = row.Timestamp
		}
		return !current.Failed() || r.completions == len(r.turn.Completed)
	}
	if row.Payload.TurnID == current.ID {
		// An older, typed completion takes precedence over an untyped alias.
		if current.Outcome == "" && row.terminalOutcome() != "" {
			*current = row.wakeCompletion(time.Time{})
		}
		return false
	}
	if current.StartedAt.IsZero() {
		return true
	}
	r.turn.Completed[r.completions] = row.wakeCompletion(time.Time{})
	r.completions++
	return false
}

// trackNewest reads backward to the newest completion. A running turn has
// none of its own, so with history the search continues behind its start.
func (r *reverseWakeRollout) trackNewest(row codexTurnRecord) bool {
	switch {
	case !r.running:
		r.turn.apply(row)
		if r.turn.State == TurnInProgress {
			r.running = true
			return !r.history
		}
	case wakeLifecycleStarts(row):
		return row.Payload.TurnID != r.turn.ID // an earlier turn left no terminal row
	default:
		r.turn.Completed[0] = row.wakeCompletion(time.Time{})
	}
	r.completions = 1
	return false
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

func (c *wakeRolloutCursor) update(ctx context.Context, thread string, refresh bool, observe func(WakeTurn)) {
	if refresh || c.path == "" || !c.readAppend(ctx, time.Now(), observe) {
		*c = followWakeRollout(ctx, thread)
	}
}

func (c *wakeRolloutCursor) readAppend(ctx context.Context, now time.Time, observe func(WakeTurn)) bool {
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
	observed, ok := rolloutObservedAt(info.ModTime(), now)
	if ctx.Err() != nil || !ok {
		return true
	}
	// Date the read after the file was examined. Every byte counted in that
	// size was written before it, so a row stamped after the moment the read
	// began is still not from the future. Decoding against the earlier time
	// dropped such rows and moved the offset past them for good: a Linux mtime
	// is coarse enough to sit before that moment, so the check above did not
	// defer the read.
	if !c.advance(ctx, f, info.Size(), laterTime(now, time.Now()), observe) {
		return false
	}
	c.info = info
	c.turn.ObservedAt = observed
	return true
}

func (c *wakeRolloutCursor) advance(
	ctx context.Context, f io.ReaderAt, size int64, now time.Time, observe func(WakeTurn),
) bool {
	buf := make([]byte, min(size-c.offset, codexTurnTailBytes))
	for c.offset < size && ctx.Err() == nil {
		data := buf[:min(size-c.offset, int64(len(buf)))]
		if _, err := f.ReadAt(data, c.offset); err != nil {
			return false
		}
		c.foldAppend(data, now, observe)
		c.offset += int64(len(data))
	}
	return c.offset == size
}

func (c *wakeRolloutCursor) foldAppend(chunk []byte, now time.Time, observe func(WakeTurn)) {
	for len(chunk) > 0 {
		line, rest, found := bytes.Cut(chunk, []byte{'\n'})
		if !found {
			c.pending.append(line)
			c.turn.OpenToolCallAt = time.Time{}
			return
		}
		if len(c.pending.data) != 0 || c.pending.skipped {
			c.pending.append(line)
			if c.pending.skipped {
				c.tools = wakeToolCalls{unknown: true}
			}
			line, c.pending = c.pending.data, wakeRolloutLine{}
		}
		if row, ok := decodeWakeLifecycle(line, now); ok {
			c.applyLifecycle(row, now, observe)
		} else {
			c.tools.read(line, now, c.turn.ID)
			c.tools.project(&c.turn)
		}
		chunk = rest
	}
}

func (c *wakeRolloutCursor) applyLifecycle(row codexTurnRecord, now time.Time, observe func(WakeTurn)) {
	prior := c.turn.Completed[0]
	priorID, priorStart := c.turn.ID, c.turn.StartedAt
	c.turn.apply(row)
	if c.turn.State != TurnInProgress || c.turn.ID != priorID || !c.turn.StartedAt.Equal(priorStart) {
		c.tools = wakeToolCalls{}
	}
	c.tools.project(&c.turn)
	current := c.turn.Completed[0]
	if observe != nil && current != prior && current.Outcome != "" {
		// A file notification can batch recovery and the next episode.
		// Settle each terminal boundary before projecting the latest activity.
		c.turn.ObservedAt = now
		observe(c.turn)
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
	case "task_started", "turn_started", "task_complete", "turn_completed", "turn_aborted":
		return row, true
	default:
		return row, false
	}
}

func wakeLifecycleStarts(row codexTurnRecord) bool {
	return row.Payload.Type == "task_started" || row.Payload.Type == "turn_started"
}

func (turn *WakeTurn) apply(row codexTurnRecord) {
	if row.Payload.Type == "turn_aborted" {
		if turn.ID == "" || turn.ID == row.Payload.TurnID {
			*turn = WakeTurn{
				ID: row.Payload.TurnID, AbortedAt: row.Timestamp,
				TurnActivity: TurnActivity{State: TurnBetween, ObservedAt: turn.ObservedAt},
			}
		}
		return
	}
	if wakeLifecycleStarts(row) {
		turn.ID, turn.StartedAt, turn.State = row.Payload.TurnID, row.Timestamp, TurnInProgress
		turn.AbortedAt = time.Time{}
		return
	}
	if !turn.AbortedAt.IsZero() && (row.Payload.TurnID == turn.ID || !row.Timestamp.After(turn.AbortedAt)) {
		return
	}
	if slices.ContainsFunc(turn.Completed[1:], func(c WakeTurnCompletion) bool { return c.ID == row.Payload.TurnID }) ||
		turn.Completed[0].ID == row.Payload.TurnID && turn.ID != row.Payload.TurnID {
		return // a repeated terminal event cannot replace a newer turn
	}
	if turn.ID != row.Payload.TurnID {
		turn.StartedAt = time.Time{}
	}
	turn.AbortedAt = time.Time{}
	turn.ID, turn.State = row.Payload.TurnID, TurnBetween
	completion := row.wakeCompletion(turn.StartedAt)
	if prior := &turn.Completed[0]; prior.ID == completion.ID {
		if prior.Outcome == "" && completion.Outcome != "" {
			*prior = completion
		}
		return
	}
	copy(turn.Completed[1:], turn.Completed[:len(turn.Completed)-1])
	turn.Completed[0] = completion
}

func (row codexTurnRecord) wakeCompletion(started time.Time) WakeTurnCompletion {
	completion := WakeTurnCompletion{
		ID: row.Payload.TurnID, StartedAt: started, CompletedAt: row.Timestamp, Outcome: row.terminalOutcome(),
	}
	if completion.Outcome == core.CodexTurnError {
		completion.Cause, completion.RetryAt = row.usageLimit()
	}
	if completion.Outcome == core.CodexTurnModelRefusal {
		completion.Cause = row.refusalCause()
	}
	return completion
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
	cursor := followWakeRollout(ctx, thread)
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
			cursor.update(ctx, thread, refresh, observe)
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

type rolloutWatchRegistration interface {
	WatchList() []string
	Add(string) error
	Remove(string) error
}

func attachWakeRollout(w rolloutWatchRegistration, thread string, dirs []string) error {
	wanted := wakeRolloutWatchTargets(thread, dirs)
	// A directory can appear between choosing its nearest existing parent
	// and subscribing to that parent. The new directory then creates files
	// outside the watch. Recheck the targets while the old watches are
	// armed. The normal creation sequence descends at most through
	// sessions/year/month/day and then the rollout itself.
	for range 6 {
		if err := addRolloutWatches(w, wanted); err != nil {
			return err
		}
		wanted = wakeRolloutWatchTargets(thread, dirs)
		current := w.WatchList()
		if !rolloutWatchesCover(current, wanted) {
			continue
		}
		for _, path := range current {
			if !wanted[path] {
				_ = w.Remove(path)
			}
		}
		return nil
	}
	return errors.New("rollout paths kept changing during watch registration")
}

func wakeRolloutWatchTargets(thread string, dirs []string) map[string]bool {
	wanted := map[string]bool{}
	for _, path := range codexTurnRollouts(codexHome(), thread) {
		wanted[path] = true
	}
	if len(wanted) == 0 {
		return rolloutParentDirs(dirs)
	}
	return wanted
}

func addRolloutWatches(w rolloutWatchRegistration, wanted map[string]bool) error {
	current := w.WatchList()
	for path := range wanted {
		if !slices.Contains(current, path) {
			// kqueue can wrap an ENOENT from enumerating a directory
			// entry that was just renamed into the real rollout.
			if err := w.Add(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

func rolloutWatchesCover(current []string, wanted map[string]bool) bool {
	for path := range wanted {
		if !slices.Contains(current, path) {
			return false
		}
	}
	return true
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

func laterTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
