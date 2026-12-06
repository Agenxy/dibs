// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package paths

import (
	"os"
	"path/filepath"
	"strconv"
	"time"
)

func stopRequestPath(pid int) string {
	return filepath.Join(RunRegistryDir(), strconv.Itoa(pid)+".stop")
}

// RecordCLIStop records that the explicit CLI verb requested shutdown. The
// marker lives beside the PID registration and neither authorizes nor sends
// a signal. Its modification time is the request time.
func RecordCLIStop(pid int) error {
	f, err := os.CreateTemp(RunRegistryDir(), ".stop-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), stopRequestPath(pid))
}

// RecentCLIStop reports a nearby explicit request for this process. It is
// evidence for logging, and the OS signal remains the shutdown trigger.
func RecentCLIStop(pid int, startedAt, now time.Time) bool {
	info, err := os.Lstat(stopRequestPath(pid))
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	requestedAt := info.ModTime()
	return !requestedAt.Before(startedAt) && !requestedAt.After(now) && now.Sub(requestedAt) <= time.Minute
}
