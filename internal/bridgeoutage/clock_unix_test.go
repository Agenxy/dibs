// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package bridgeoutage

import "testing"

func TestNativeClockPairIsAvailableWithoutWallTime(t *testing.T) {
	a, err := ReadClocks()
	if err != nil || !a.Valid {
		t.Fatal("native elapsed clocks unavailable", err)
	}
	b, err := ReadClocks()
	if err != nil || !b.Valid || b.Awake < a.Awake || b.Continuous < a.Continuous {
		t.Fatal("native elapsed clocks invalid/backwards", err)
	}
	if a.Network || b.Network {
		t.Fatal("clock read invented network evidence")
	}
}
