// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build !darwin && !linux

package main

import (
	"errors"
	"os"
)

func openPrivateAuditDirectory(*os.File, string, os.FileInfo) (*os.File, error) {
	return nil, errors.New("metadata-only no-follow directory auditing is unavailable on this platform")
}

func openPrivateAuditConfig(string, os.FileInfo) (*os.File, error) {
	return nil, errors.New("no-follow configuration reads are unavailable on this platform")
}
