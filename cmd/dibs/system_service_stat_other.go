// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build !darwin && !linux

package main

import "os"

func systemFileIDs(os.FileInfo) (uint32, uint32, bool) { return 0, 0, false }
