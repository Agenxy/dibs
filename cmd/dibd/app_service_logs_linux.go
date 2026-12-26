// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import "github.com/agenxy/dibs/internal/privatelog"

// Linux normally logs to the console/journal. Only the existing explicit
// service-file opt-in (or an inherited data log) selects a private file.
func appServiceLogs(dir string) {
	privatelog.Configure(dir, "dibd.log")
}
