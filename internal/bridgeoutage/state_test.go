// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package bridgeoutage

import (
	"testing"
	"time"
)

func online(at time.Duration) Sample {
	return Sample{Awake: at, Continuous: at, Valid: true, Network: true}
}

func TestOneAttemptAndFiveHealthyMinutesBeforeAnotherEpisode(t *testing.T) {
	s := &State{}
	if s.Observe(online(0), Lost) != None || s.Observe(online(Grace-time.Nanosecond), Check) != None {
		t.Fatal("short outage notified")
	}
	if s.Observe(online(Grace), Check) != Attempt || !s.Latched {
		t.Fatal("five awake minutes did not latch one attempt")
	}
	for i := range 5 {
		at := time.Duration(i+1) * time.Hour
		if s.Observe(online(at), Activity) != None || s.Observe(online(at+time.Second), Lost) != None ||
			s.Observe(online(at+10*time.Minute), Check) != None {
			t.Fatal("flapping posted another notice")
		}
	}
	if s.Observe(online(6*time.Hour), Activity) != None ||
		s.Observe(online(6*time.Hour+Grace), Activity) != Clear || s.Latched {
		t.Fatal("stable five-minute recovery did not silently clear")
	}
	if s.Observe(online(7*time.Hour), Lost) != None || s.Observe(online(7*time.Hour+Grace), Check) != Attempt {
		t.Fatal("a later genuine episode was suppressed")
	}
}

func TestSleepAndOfflineRequireFreshGrace(t *testing.T) {
	for _, cause := range []string{"sleep", "short-sleep", "offline", "invalid-clock", "backwards-clock"} {
		t.Run(cause, func(t *testing.T) {
			s := &State{}
			s.Observe(online(0), Lost)
			s.Observe(online(4*time.Minute), Check)
			interrupted := online(5 * time.Minute)
			switch cause {
			case "sleep":
				interrupted.Continuous += 8 * time.Hour
			case "short-sleep":
				interrupted.Continuous += time.Second
			case "offline":
				interrupted.Network = false
			case "invalid-clock":
				interrupted.Valid = false
			case "backwards-clock":
				interrupted.Awake = time.Second
			}
			if s.Observe(interrupted, Check) != None {
				t.Fatal("interruption produced instant notice")
			}
			fresh := online(10 * time.Hour)
			if s.Observe(fresh, Lost) != None || s.Observe(online(10*time.Hour+Grace-time.Second), Check) != None ||
				s.Observe(online(10*time.Hour+Grace), Check) != Attempt {
				t.Fatal("fresh awake loss interval not required")
			}
		})
	}
}

func TestRestartKeepsAttemptButNeverCarriesPendingDuration(t *testing.T) {
	for _, latched := range []bool{false, true} {
		s := &State{Latched: latched}
		if s.Observe(online(20*time.Hour), Lost) != None {
			t.Fatal("restart posted at once")
		}
		got := s.Observe(online(20*time.Hour+Grace), Check)
		if (got == Attempt) == latched {
			t.Fatal("persisted latch lost, or pending old time inherited")
		}
	}
}

func TestBriefPlannedRestartNeedsNoExtraSuppressionState(t *testing.T) {
	s := &State{}
	if s.Observe(online(0), Lost) != None || s.Observe(online(time.Minute), Activity) != None ||
		s.Observe(online(Grace), Check) != None || s.Latched {
		t.Fatal("one-minute restart emitted a notice")
	}
}
