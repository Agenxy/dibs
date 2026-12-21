// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package bridgeoutage

import "golang.org/x/sys/unix"

const (
	awakeClock      = unix.CLOCK_MONOTONIC
	continuousClock = unix.CLOCK_BOOTTIME
)
