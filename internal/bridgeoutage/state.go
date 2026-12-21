// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// Package bridgeoutage classifies local subscription observations. It owns no
// board state or network probe; losing it cannot lose coordination data.
package bridgeoutage

import "time"

// Grace is both the sustained-loss delay and the stable-recovery interval.
const Grace = 5 * time.Minute

// Event distinguishes positive stream activity, observed failure and a timer.
type Event uint8

// Subscription observations are local inputs, never board events.
const (
	Check Event = iota
	Activity
	Lost
)

// Action is a decision requiring an external receipt update before UI contact.
type Action uint8

// None leaves the receipt alone; Attempt and Clear require durable updates.
const (
	None Action = iota
	Attempt
	Clear
)

// Sample uses clocks with the same units but separate sleep contracts. No
// timestamp is serialized. Brief planned restarts use the same five-minute
// grace, rather than changing stop semantics or adding a separate mute state.
type Sample struct {
	Awake, Continuous time.Duration
	Valid, Network    bool
}

// State is a derived local episode, reconstructed from observations and latch.
type State struct {
	Latched bool
	prior   Sample
	have    bool
	lost    bool
	healthy bool
	since   time.Duration
}

func (s *State) reset() { s.lost, s.healthy = false, false }

// ContinuousSince rejects sleep, invalid or backwards clocks. The allowance
// covers the short gap between two distinct native clock reads, not wall time.
func (s Sample) ContinuousSince(prior Sample) bool {
	awake, continuous := s.Awake-prior.Awake, s.Continuous-prior.Continuous
	return s.Valid && prior.Valid && awake >= 0 && continuous >= 0 &&
		continuous-awake <= time.Millisecond && awake-continuous <= time.Millisecond
}

// Observe is deterministic. A timer expiry must call it with a fresh sample;
// wall time or the timer firing alone never establishes five awake minutes.
func (s *State) Observe(now Sample, event Event) Action {
	if !now.Valid || !now.Network {
		s.reset()
		s.have = false
		return None
	}
	if s.have && !now.ContinuousSince(s.prior) {
		s.reset() // sleep or uncertain clock: fresh grace, never an instant post
	}
	s.prior, s.have = now, true
	if event == Activity {
		if !s.healthy {
			s.since = now.Awake
		}
		s.healthy, s.lost = true, false
		if now.Awake-s.since >= Grace && s.Latched {
			s.Latched = false
			return Clear
		}
		return None
	}
	if event == Lost && !s.lost {
		s.lost, s.healthy, s.since = true, false, now.Awake
	}
	if s.lost && !s.Latched && now.Awake-s.since >= Grace {
		s.Latched = true // persistence must succeed before the caller posts
		return Attempt
	}
	return None
}

// Remaining arms only the current outage deadline, never a monitoring poll.
// Activity/recovery cancels it. Positive stream activity clears the latch only
// after a stable healthy interval, so repeated flapping cannot post repeatedly.
func (s *State) Remaining() (time.Duration, bool) {
	if !s.have || !s.lost || s.Latched {
		return 0, false
	}
	d := Grace - (s.prior.Awake - s.since)
	if d < 0 {
		d = 0
	}
	return d, true
}
