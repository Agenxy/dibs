// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import "golang.org/x/sys/unix"

// Access checks search/traversal for the actual limited real UID. Admission
// separately requires real UID == effective UID == the receipt's nonroot UID.
// No chdir, listing, transcript read or credential output is needed.
func directorySearch(path string) error { return unix.Access(path, unix.X_OK) }
