// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build !darwin && !linux

package bridgeoutage

import "errors"

// ReadClocks refuses platforms without a measured awake/continuous clock pair.
func ReadClocks() (Sample, error) {
	return Sample{}, errors.New("awake-time outage observation is unsupported on this platform")
}
