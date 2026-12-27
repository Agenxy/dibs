// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import "time"

func (e *Engine) senderQueuedNoticeWithToolWait(
	group senderWakeTurnGroup, serials []string, poll time.Time, first string, now time.Time,
) string {
	text := senderQueuedNotice(group, serials, poll, first)
	if group.usage == "" && poll.IsZero() {
		text += e.senderToolWaitNote(group.recipient, group.started, now)
	}
	return text
}

// The advice uses the same verified activity evidence as contact deferral. It
// neither schedules a wake nor asserts that approval is required.
//
// It is also composed into socket notices, and buildWakePlan does that with
// e.wakers.mu held. So it reads only what the writer owns: taking that lock
// here parks the writer for good, and every call to the board times out.
func (e *Engine) senderToolWaitNote(recipient string, started, now time.Time) string {
	l := e.state.Agents[recipient]
	if l == nil {
		return ""
	}
	turn := e.runningSenderWakeTurn(l, now)
	if !turn.StartedAt.Equal(started) ||
		turn.OpenToolCallAt.IsZero() || now.Sub(turn.OpenToolCallAt) < 30*time.Minute {
		return ""
	}
	return "; its current tool call has been open since " + wakeTime(turn.OpenToolCallAt) +
		" and may be waiting for approval"
}
