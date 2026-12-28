// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build linux

package paths

import "syscall"

func ctimeOf(st *syscall.Stat_t) int64 {
	return st.Ctim.Nano()
}
