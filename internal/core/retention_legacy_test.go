// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "time"

// Historical unit fixtures call GC directly with the current policy. Keep that
// convenience out of production: its sweep path always supplies recorded inputs.
func (s *State) gc(now time.Time, purgeMail, clampWatermark, keepOwed bool) ([]Event, bool) {
	return s.gcWithLimits(now, purgeMail, clampWatermark, keepOwed, s.Limits)
}
