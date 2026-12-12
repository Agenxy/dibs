// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "time"

// startResponseClock is only for the new send op shape. A historical message
// has a zero response window and keeps its send-time deadline on replay.
func startResponseClock(m *Message, now time.Time) {
	if m.ResponseWindowSec > 0 && m.Deadline.IsZero() {
		m.Deadline = now.Add(time.Duration(m.ResponseWindowSec) * time.Second)
	}
}
