// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"context"
	"time"
)

// WakeAppLifetime is derived kernel evidence, not a thread owner or receipt.
// A known absent app has no start. An unreadable/ambiguous main is unknown.
type WakeAppLifetime struct {
	Known      bool
	StartedAt  time.Time
	ObservedAt time.Time
}

// ObserveWakeAppLifetime is bounded and belongs off the writer. Only the
// actual main executable counts, never helpers surviving an app Quit.
func ObserveWakeAppLifetime() WakeAppLifetime {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	p, err := appProcessPass(ctx)
	if err != nil {
		return WakeAppLifetime{}
	}
	result := WakeAppLifetime{Known: true}
	for pid, row := range p.rows {
		if row.kernel.PID != 0 && row.comm != "ChatGPT" {
			continue
		}
		path := p.readPath(pid, false)
		if path.state == processUnknown {
			return WakeAppLifetime{}
		}
		if path.state != processPresent || path.value != chatGPTRoot+"Contents/MacOS/ChatGPT" {
			continue
		}
		if !result.StartedAt.IsZero() {
			return WakeAppLifetime{} // two main processes cannot identify the owner
		}
		started := row.kernel.Start
		if started.IsZero() {
			// The legacy inventory normalizes UTC but has whole-second
			// resolution. Its upper edge, not its floor, can prove precedence.
			started, err = time.Parse("Mon Jan 2 15:04:05 2006", row.start)
			if err != nil {
				return WakeAppLifetime{}
			}
			started = started.Add(time.Second)
		}
		result.StartedAt = started
	}
	result.ObservedAt = time.Now()
	return result
}

// ActiveSince keeps the old recency rule when evidence is missing. Only a
// current main process that predates an observed open call extends it.
func (turn WakeTurn) ActiveSince(now, idleBefore time.Time, app WakeAppLifetime) bool {
	if turn.State != TurnInProgress || turn.StartedAt.IsZero() || turn.ObservedAt.After(now) {
		return false
	}
	if turn.ObservedAt.After(idleBefore) {
		return true
	}
	return !turn.OpenToolCallAt.IsZero() && !turn.OpenToolCallAt.Before(turn.StartedAt) &&
		!turn.OpenToolCallAt.After(now) && app.Known && !app.StartedAt.IsZero() &&
		app.StartedAt.Before(turn.OpenToolCallAt) && app.ObservedAt.After(idleBefore) && !app.ObservedAt.After(now)
}
