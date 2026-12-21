// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import "github.com/agenxy/dibs/internal/privatelog"

// The embedded manifest cannot interpolate a user's board path. Preserve the
// legacy unit's log destination from inside the final, pinned service image.
func appServiceLogs(dir string) {
	privatelog.Configure(dir, "dibd.log")
}
