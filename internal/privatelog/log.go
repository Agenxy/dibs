// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// Package privatelog keeps service diagnostics private without making logging
// a prerequisite for coordination. No log refusal may take the board down.
package privatelog

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"

	"github.com/agenxy/dibs/internal/localtransport"
)

// Open prefers the ordinary log, then a fresh private sibling, then /dev/null.
// The returned warning explains why the normal path could not be used. The
// rejected object is never written, chmodded, removed or renamed.
func Open(dir, name string) (*os.File, error) {
	path := filepath.Join(dir, name)
	if filepath.Base(name) != name || !strings.HasSuffix(name, ".log") {
		return discard(errors.New("invalid private log basename"))
	}
	f, err := localtransport.OpenPrivateLog(path)
	if err == nil {
		return f, nil
	}
	if check := localtransport.CheckDir(dir, false); check == nil {
		fallback, ferr := os.CreateTemp(dir, strings.TrimSuffix(name, ".log")+".fallback-*.log")
		if ferr == nil {
			return fallback, fmt.Errorf("normal log unavailable (%w); using private fallback %s", err, fallback.Name())
		}
		err = errors.Join(err, ferr)
	}
	return discard(err)
}

func discard(reason error) (*os.File, error) {
	f, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0o600)
	return f, errors.Join(reason, err)
}

// Configure redirects service stderr/stdout AND the runtime's independently
// duplicated crash output. Call before opening the listener or logging setup
// errors; help and read-only commands must never call it.
func Configure(dir, name string) {
	f, warning := Open(dir, name)
	if f == nil {
		return
	} // no available descriptor, still never block serving
	stable, dupErr := duplicate(f)
	_ = f.Close()
	if dupErr != nil {
		return
	}
	f = stable
	defer func() { _ = f.Close() }()
	err := debug.SetCrashOutput(f, debug.CrashOptions{})
	redirectErr := redirect(f)
	if redirectErr != nil {
		return
	} // do not write a warning to an unsafe old fd
	if err != nil {
		slog.Warn("independent crash log unavailable", "err", err)
	}
	if warning != nil {
		slog.Warn("private service log fallback", "err", warning)
	}
}

// Inherited reports an old launchd unit's redirected data log. Its descriptor
// may already point through a symlink: Configure must replace it, not trust it.
func Inherited(dir, name string) bool {
	actual, err := os.Stderr.Stat()
	if err != nil || !actual.Mode().IsRegular() {
		return false
	}
	// #nosec G703 -- fixed caller-selected log basename under the profile.
	want, err := os.Stat(filepath.Join(dir, name))
	return err == nil && os.SameFile(actual, want)
}
