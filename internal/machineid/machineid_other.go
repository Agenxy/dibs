// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build !darwin && !linux && !windows

package machineid

// platformID is unknown here, which Fingerprint reports as "".
func platformID() string { return "" }
