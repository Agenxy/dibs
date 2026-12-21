// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build !darwin && !linux

package main

import "errors"

func directorySearch(string) error {
	return errors.New("directory search-denial probe is unsupported on this platform; check did not run")
}
