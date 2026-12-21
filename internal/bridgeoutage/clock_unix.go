// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package bridgeoutage

import (
	"time"

	"golang.org/x/sys/unix"
)

// ReadClocks samples elapsed OS clocks, never wall time. The caller supplies
// separately observed Network input; connectivity is never inferred here.
func ReadClocks() (Sample, error) {
	var awake, continuous unix.Timespec
	if err := unix.ClockGettime(awakeClock, &awake); err != nil {
		return Sample{}, err
	}
	if err := unix.ClockGettime(continuousClock, &continuous); err != nil {
		return Sample{}, err
	}
	return Sample{Awake: time.Duration(awake.Nano()), Continuous: time.Duration(continuous.Nano()), Valid: true}, nil
}
