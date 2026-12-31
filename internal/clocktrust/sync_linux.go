// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package clocktrust

import (
	"time"

	"golang.org/x/sys/unix"
)

// Trusted reports the kernel's UTC synchronization bit. Modes is zero, so
// adjtimex only reads status and needs no clock-setting capability.
func Trusted() bool {
	var reading unix.Timex
	_, err := unix.Adjtimex(&reading)
	return err == nil && reading.Status&unix.STA_UNSYNC == 0
}

// Uptime measures elapsed time since the platform clock started.
func Uptime() (time.Duration, bool) {
	var reading unix.Timespec
	err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &reading)
	return time.Duration(reading.Nano()), err == nil
}
