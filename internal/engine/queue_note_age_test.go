// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

// agenxy-design, 2026-10-22: send() said "Last native app notice: accepted"
// from an observation 18774s old, about an earlier message, while this
// message's own wake had failed. The note has to say how old it is.
func TestAStaleNativeAcceptanceSaysHowOldItIs(t *testing.T) {
	stale := queueWakeNote(core.Result{"native_delivery": "accepted", "observation_age_seconds": int64(18774)})
	if !strings.Contains(stale, "accepted, 5h12m ago, before this message") {
		t.Fatalf("a five-hour-old acceptance reads as current: %q", stale)
	}
	fresh := queueWakeNote(core.Result{"native_delivery": "accepted", "observation_age_seconds": int64(5)})
	if strings.Contains(fresh, "ago") || !strings.Contains(fresh, "Last native app notice: accepted") {
		t.Fatalf("a fresh acceptance changed wording: %q", fresh)
	}
}

func TestRetainedQueueWakeNoteNamesTheObservedTurn(t *testing.T) {
	now := time.Unix(1796100000, 0).UTC()
	issued := now.Add(-time.Hour)
	earlier := issued.Add(-time.Minute)
	later := issued.Add(time.Minute)
	for _, tc := range []struct {
		name string
		turn harnessenv.WakeTurn
		want string
	}{
		{"running", harnessenv.WakeTurn{
			TurnActivity: harnessenv.TurnActivity{State: harnessenv.TurnInProgress, ObservedAt: now},
			StartedAt:    earlier,
		}, "after the running turn that started at " + wakeTime(earlier) + " ends"},
		{"later", harnessenv.WakeTurn{StartedAt: later}, "started a turn at " + wakeTime(later) + " after"},
		{"unknown", harnessenv.WakeTurn{}, "A later turn start is unconfirmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			note := retainedQueueWakeNote(issued, tc.turn, now,
				tc.turn.ActiveSince(now, now.Add(-contactActivityGrace), harnessenv.WakeAppLifetime{}))
			if !strings.Contains(note, "issued at "+wakeTime(issued)) ||
				!strings.Contains(note, tc.want) || !strings.Contains(note, "This message's wake and read status are unconfirmed") ||
				strings.Contains(note, "stale") || strings.Contains(note, "Wake age") {
				t.Fatalf("unexpected retained queue note: %q", note)
			}
		})
	}
}
