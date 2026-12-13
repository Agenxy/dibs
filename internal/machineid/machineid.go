// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// Package machineid fingerprints the computer a process runs on.
//
// A Dibs data directory can be copied to another computer, which is how a
// hub moves (docs/STANDBY.md), and nothing in the directory itself says the
// copy has moved: every id it remembers names the machine it came FROM. A
// daemon that adopts those ids on the new machine serves as the old one, so
// it reads the old machine's agents as its own. The fingerprint is what
// lets a daemon notice the move instead.
//
// The value is a hash of the operating system's own machine identifier, so
// the raw identifier never reaches a file, and it is "" where none can be
// read. An empty fingerprint is "unknown", never "different".
package machineid

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
)

// EnvOverride names a stable identifier for a computer whose operating
// system has none it keeps, a container image above all: one whose
// machine-id is regenerated when it is recreated would otherwise read as a
// different computer each time, and a board in it would refuse to start.
const EnvOverride = "DIBS_MACHINE_ID"

// read returns the operating system's raw identifier for this computer, or
// "". Replaceable by tests.
var read = platformID

// Fingerprint is this computer's identity as Dibs records it, or "" when the
// operating system offers none.
func Fingerprint() string {
	raw := strings.TrimSpace(os.Getenv(EnvOverride))
	if raw == "" {
		raw = strings.TrimSpace(read())
	}
	if raw == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("dibs-machine-v1\x00" + raw))
	return hex.EncodeToString(sum[:16])
}

// SetForTest makes Fingerprint report raw as the operating system's
// identifier until the returned function restores it.
// It ignores EnvOverride.
func SetForTest(raw string) (restore func()) {
	old := read
	read = func() string { return raw }
	_ = os.Unsetenv(EnvOverride)
	return func() { read = old }
}
