// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package clocktrust

import (
	"sync"
	"time"
)

// AccessClock measures credential age from the last trusted UTC observation.
// A fresh process cannot vouch for persisted expiries until it has one.
type AccessClock struct {
	mu     sync.Mutex
	utc    time.Time
	uptime time.Duration
}

// Observe anchors age to a trusted wall reading while retaining monotonic progress.
func (c *AccessClock) Observe(utc time.Time) {
	// The UTC comparison must use wall readings. Elapsed access age comes
	// from clockUptime alone, including when the wall clock steps backwards.
	utc = utc.UTC()
	uptime, ok := clockUptime()
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.utc.IsZero() {
		floor := c.utc.Add(uptime - c.uptime)
		if utc.Before(floor) {
			utc = floor
		}
	}
	c.utc, c.uptime = utc, uptime
}

// Now returns the estimated UTC time, or false before the first trusted sample.
func (c *AccessClock) Now() (time.Time, bool) {
	uptime, ok := clockUptime()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !ok || c.utc.IsZero() || uptime < c.uptime {
		return time.Time{}, false
	}
	return c.utc.Add(uptime - c.uptime), true
}
