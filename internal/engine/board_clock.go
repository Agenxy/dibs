// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"log/slog"
	"time"

	"github.com/agenxy/dibs/internal/clocktrust"
)

// All fields are owned by the writer after starting. The sampling callback
// reads local clock health and does not set the clock or contact a server.
type boardClock struct {
	trusted    func() bool
	access     clocktrust.AccessClock
	durable    time.Time
	observedAt time.Time
	anchor     time.Time
	canExpire  bool
	warned     bool
	expiryLag  time.Duration
	lagSince   time.Time
}

// SetClockTrust supplies a clock-health observation before Run.
func (e *Engine) SetClockTrust(trusted func() bool) { e.clock.trusted = trusted }

// AccessTime is independent of the board's destructive expiry cutoff.
func (e *Engine) AccessTime() (time.Time, bool) {
	if e.clock.trusted == nil {
		return time.Now(), true
	}
	return e.clock.access.Now()
}

func (e *Engine) startBoardClock(wall time.Time) {
	if e.clock.trusted == nil {
		// Platforms without a synchronization observation retain their
		// existing wall-clock policy, including the historical sweep format.
		e.clock.canExpire = true
		return
	}
	wall = wall.UTC()
	if prior, ok := e.led.(interface{ LatestOperationTime() time.Time }); ok {
		e.clock.durable = prior.LatestOperationTime().UTC()
	}
	e.clock.observedAt = time.Now()
	trust := e.clock.trusted()
	e.clock.canExpire = trust && !wall.Before(e.clock.durable)
	e.clock.anchor = wall
	if !e.clock.canExpire && !e.clock.durable.IsZero() {
		e.clock.anchor = e.clock.durable
	}
	e.clock.sample(wall, trust)
}

func (c *boardClock) sample(wall time.Time, trust bool) {
	// UTC ordering and offsets use wall readings. Only observedAt and
	// lagSince measure elapsed time using Go's monotonic clock.
	wall = wall.UTC()
	if trust {
		c.access.Observe(wall)
	}
	wasTrusted := c.canExpire
	c.canExpire = trust && !wall.Before(c.durable)
	if c.canExpire {
		if !wasTrusted {
			estimated := laterTime(c.anchor.Add(time.Since(c.observedAt)), c.durable)
			if lag := wall.Sub(c.expiryAt(estimated)); lag > 0 {
				c.expiryLag, c.lagSince = lag, time.Now()
			}
		}
		c.anchor, c.observedAt = wall, time.Now()
	}
	if !c.canExpire && !c.warned {
		c.warned = true
		slog.Warn("board clock is untrusted; time-based expiry is paused",
			"hint", "run dibs doctor on the server and check its system time synchronization")
	}
}

func (c *boardClock) expiryAt(now time.Time) time.Time {
	const maxResponseWindow = 7 * 24 * time.Hour
	if c.expiryLag > 0 && time.Since(c.lagSince) < maxResponseWindow {
		return now.Add(-c.expiryLag)
	}
	return now
}

// deadlineTime also protects UI decisions that inspect mail deadlines before
// the sweep changes the message state.
func (c *boardClock) deadlineTime(wall time.Time) time.Time {
	if !c.observedAt.IsZero() && !c.canExpire {
		return time.Time{}
	}
	return c.expiryAt(c.at(wall))
}

func (c *boardClock) noteAppend(now time.Time) {
	if !c.observedAt.IsZero() {
		c.durable = now.UTC()
	}
}

func (c *boardClock) at(wall time.Time) time.Time {
	if c.observedAt.IsZero() {
		return wall
	}
	return laterTime(c.anchor.Add(time.Since(c.observedAt)), c.durable)
}

func laterTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}
	return a
}
