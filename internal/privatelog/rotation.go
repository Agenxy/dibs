// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package privatelog

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"sync"

	"github.com/agenxy/dibs/internal/localtransport"
)

// ThresholdBytes is a rotation threshold, not a strict byte ceiling. Raw
// descriptor writes are observed at the next managed write (or process start).
const ThresholdBytes int64 = 20 << 20

// RetainedFiles counts older logs for each managed service log.
const RetainedFiles = 3

// BridgeLogName is the host bridge's private service log basename.
const BridgeLogName = "host-bridge.log"

// Set only in disposable fixture builds to exercise the real daemon. Empty
// selects ThresholdBytes. Keep a literal initializer: -X cannot replace a
// value assigned by a runtime initializer.
var rotationThreshold string

// RotationTempPrefix names a private, numeric os.CreateTemp staging file.
// A crash can leave one behind; upgrade inventory must recognize it too.
const RotationTempPrefix = ".dibd-log-rotation-"

// RotationLockName is never renamed or unlinked by rotation. A second startup
// reaches logging before the board lock, so the mutex alone is insufficient.
const RotationLockName = "dibd.log.lock"

var serviceOutput = managedOutput{}

type managedOutput struct {
	mu      sync.Mutex
	current *rotation
}

type rotation struct {
	file   *os.File
	path   string
	limit  int64
	warned bool
	owner  *os.File
}

// Writer is the daemon's ordinary stderr writer, with a post-write rotation
// check only when Configure selected a managed private service log. Console,
// journald, help and read-only invocations do not acquire a file sink.
func Writer() io.Writer { return &serviceOutput }

func (w *managedOutput) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := os.Stderr.Write(p)
	if w.current != nil {
		w.current.check()
	}
	return n, err
}

func (r *rotation) check() {
	err := r.checkCurrent()
	if err == nil {
		return
	}
	if !r.warned {
		r.warned = true
		name := filepath.Base(r.path)
		// Never recurse through Writer while holding its lock. The warning is
		// itself an allowed single-write overshoot; serving keeps the old sink.
		hint := fmt.Sprintf("inspect %s, its numbered archives and %s.lock", name, name)
		slog.New(slog.NewTextHandler(r.file, nil)).Warn("private service log rotation failed",
			"err", err, "hint", hint+"; serving continues on the existing log")
	}
}

// ServiceLogNames is the exact reserved set. Never glob or delete similarly
// named operator files, fallback files, or another program's logs.
func ServiceLogNames() []string {
	return retainedNames("dibd.log")
}

// ManagedLogNames lists the daemon and host bridge logs and their exact archives.
func ManagedLogNames() []string {
	return append(ServiceLogNames(), retainedNames(BridgeLogName)...)
}

func retainedNames(base string) []string {
	names := []string{base}
	for i := 1; i <= RetainedFiles; i++ {
		names = append(names, base+"."+strconv.Itoa(i))
	}
	return names
}

func (r *rotation) rotate() error {
	path := r.path
	dir := filepath.Dir(path)
	if err := r.validate(dir, path); err != nil {
		return err
	}
	// Prepare a private replacement before moving any history. A failed open
	// cannot strand the current filename or discard its still-open descriptor.
	next, err := os.CreateTemp(dir, RotationTempPrefix+"*")
	if err != nil {
		return err
	}
	temp := next.Name()
	defer func() { _ = os.Remove(temp) }()
	_ = next.Close()
	// The replacement must have O_APPEND too, including for concurrent raw
	// descriptor/runtime writes that do not acquire the managed writer lock.
	next, err = localtransport.OpenPrivateLog(temp)
	if err != nil {
		return err
	}
	stable, err := duplicate(next)
	_ = next.Close()
	if err != nil {
		return err
	}
	return r.replace(stable, temp, path)
}

func (r *rotation) validate(dir, path string) error {
	if err := localtransport.CheckDir(dir, false); err != nil {
		return err
	}
	for _, name := range retainedNames(filepath.Base(path)) {
		candidate := filepath.Join(dir, name)
		if err := localtransport.PrivateLog(candidate); err != nil {
			if candidate != path && errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
	}
	opened, err := r.file.Stat()
	if err != nil {
		return err
	}
	current, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(opened, current) {
		return errors.New("current log path no longer identifies the open sink")
	}
	return nil
}

func (r *rotation) replace(next *os.File, temp, path string) error {
	keepNext := false
	defer func() {
		if !keepNext {
			_ = next.Close()
		}
	}()
	for i := RetainedFiles - 1; i >= 1; i-- {
		from := path + "." + strconv.Itoa(i)
		to := path + "." + strconv.Itoa(i+1)
		if err := os.Rename(from, to); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := os.Rename(path, path+".1"); err != nil {
		return err
	}
	if err := os.Rename(temp, path); err != nil {
		return errors.Join(err, os.Rename(path+".1", path))
	}
	if err := bind(next); err != nil {
		// A partial descriptor update must not silently split the sinks. Keep
		// the old descriptor alive and restore both names and all duplicates.
		restore := bind(r.file)
		move := os.Rename(path, temp)
		return errors.Join(err, restore, move, os.Rename(path+".1", path))
	}
	_ = r.file.Close()
	r.file = next
	keepNext = true
	return nil
}

func bind(f *os.File) error {
	if err := debug.SetCrashOutput(f, debug.CrashOptions{}); err != nil {
		return err // do not split the ordinary descriptors on a failed crash dup
	}
	return redirect(f)
}
