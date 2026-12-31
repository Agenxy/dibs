// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build !linux

package clocktrust

import "time"

// Trusted preserves the platform's existing wall-clock behavior.
func Trusted() bool { return true }

var started = time.Now()

// Uptime measures elapsed time since the platform clock started.
func Uptime() (time.Duration, bool) { return time.Since(started), true }
