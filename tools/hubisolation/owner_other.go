// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build !darwin && !linux

package main

import (
	"errors"
	"os"
)

func fileUID(os.FileInfo) (int, error) {
	return -1, errors.New("owner audit is supported on macOS/Linux only")
}
