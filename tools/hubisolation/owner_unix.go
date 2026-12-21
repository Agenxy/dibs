// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"errors"
	"os"
	"strconv"
	"syscall"
)

func fileUID(info os.FileInfo) (int, error) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return -1, errors.New("file owner unknown")
	}
	return strconv.Atoi(strconv.FormatUint(uint64(st.Uid), 10))
}
