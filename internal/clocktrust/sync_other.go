// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build !linux

package clocktrust

import "time"

// Trusted preserves the platform's existing wall-clock behavior.
func Trusted() bool { return true }

var started = time.Now()

func clockUptime() (time.Duration, bool) { return time.Since(started), true }
