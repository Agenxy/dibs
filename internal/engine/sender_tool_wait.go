// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import "time"

// Read-time advice uses the same verified activity evidence as contact
// deferral. It neither schedules a wake nor asserts that approval is required.
func (e *Engine) senderToolWaitNote(recipient string, started, now time.Time) string {
	l := e.state.Agents[recipient]
	if l == nil {
		return ""
	}
	turn := e.retainedQueueTurn(l)
	if !turn.StartedAt.Equal(started) || !e.recentWakeTurn(turn, now) ||
		turn.OpenToolCallAt.IsZero() || now.Sub(turn.OpenToolCallAt) < 30*time.Minute {
		return ""
	}
	return "; its current tool call has been open since " + wakeTime(turn.OpenToolCallAt) +
		" and may be waiting for approval"
}
