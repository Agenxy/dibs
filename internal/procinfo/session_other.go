// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build !darwin && !linux

package procinfo

// SessionID is unavailable here; callers treat that as no evidence.
func SessionID(int) (int, error) { return 0, ErrUnsupported }
