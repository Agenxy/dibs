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
	trusted      func() bool
	access       clocktrust.AccessClock
	durable      time.Time
	anchor       time.Time
	observedAt   time.Duration
	readUptime   func() (time.Duration, bool)
	synchronized bool
	useUTC       bool
	warned       bool
	expiryLag    time.Duration
	lagSince     time.Duration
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
	c := &e.clock
	if c.trusted == nil {
		return // platforms without a synchronization observation keep their historical policy
	}
	wall = wall.UTC()
	if prior, ok := e.led.(interface{ LatestOperationTime() time.Time }); ok {
		c.durable = prior.LatestOperationTime().UTC()
	}
	c.observedAt, c.anchor = c.uptime(), wall
	trust := c.trusted()
	c.synchronized, c.useUTC = trust, trust && !wall.Before(c.durable)
	if !c.useUTC && !c.durable.IsZero() {
		c.anchor = c.durable
	}
	c.sample(wall, trust)
}

func (c *boardClock) uptime() time.Duration {
	read := c.readUptime
	if read == nil {
		read = clocktrust.Uptime
	}
	up, ok := read()
	if !ok {
		return c.observedAt
	}
	return max(up, c.observedAt)
}

func (c *boardClock) sample(wall time.Time, trust bool) {
	if !trust {
		if !c.synchronized && !c.warned {
			c.warned = true
			slog.Warn("board UTC is unconfirmed; expiry advances from the ledger date by observed uptime",
				"hint", "run dibs doctor on the server for clock settings")
		}
		// Keep the last proven UTC anchor if the kernel stops reporting
		// synchronization. BOOTTIME continues through Linux suspend. On the
		// next UTC observation protect deadlines from any forward correction.
		c.useUTC = false
		return
	}

	wall = wall.UTC()
	c.synchronized = true
	c.access.Observe(wall)
	wasUTC := c.useUTC
	c.useUTC = !wall.Before(c.durable)
	if !c.useUTC {
		return
	}
	up := c.uptime()
	if !wasUTC {
		estimated := c.at(wall)
		if lag := wall.Sub(c.expiryAt(estimated)); lag > 0 {
			c.expiryLag, c.lagSince = lag, up
		}
	}
	c.anchor, c.observedAt = wall, up
}

func (c *boardClock) expiryAt(now time.Time) time.Time {
	const maxResponseWindow = 7 * 24 * time.Hour
	if c.expiryLag > 0 && c.uptime()-c.lagSince < maxResponseWindow {
		return now.Add(-c.expiryLag)
	}
	return now
}

func (c *boardClock) deadlineTime(wall time.Time) time.Time {
	return c.expiryAt(c.at(wall))
}

func (c *boardClock) noteAppend(now time.Time) {
	if c.trusted != nil && !c.anchor.IsZero() {
		c.durable = now.UTC()
	}
}

func (c *boardClock) at(wall time.Time) time.Time {
	if c.trusted == nil || c.anchor.IsZero() {
		return wall
	}
	return laterTime(c.anchor.Add(c.uptime()-c.observedAt), c.durable)
}

func laterTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}
	return a
}
