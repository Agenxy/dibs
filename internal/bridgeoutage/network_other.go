// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build !darwin && !linux

package bridgeoutage

import "errors"

// ReadNetworkTable refuses unsupported route-table readers, never guessing online.
func ReadNetworkTable() (NetworkTable, error) {
	return NetworkTable{}, errors.New("local route observation is unsupported")
}
