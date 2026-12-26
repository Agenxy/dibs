// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

// Send returns before its background command exits, so a configured queue is
// not an acceptance receipt. Describe acceptance only after it was observed.
// Either note replaces the fold's misleading "when it next wakes" diagnosis.
func (e *Engine) appQueueNote(agent *core.Agent) string {
	now := time.Now()
	if view := e.queueWakeView(agent, now); view != nil {
		prefix := "Stored in the mailbox for " + agent.ID + ". "
		if view["admission"] == "retained" && view["thread_state"] != "gone" {
			issued, _ := view["issued_at"].(time.Time)
			turn := e.retainedQueueTurn(agent)
			return prefix + retainedQueueWakeNote(issued, turn, now, e.recentWakeTurn(turn, now))
		}
		if view["observed_at"] != nil && view["thread_state"] != "gone" {
			prefix += "Previous app observation. "
		}
		return prefix + queueWakeNote(view)
	}
	return ""
}

func (e *Engine) retainedQueueTurn(agent *core.Agent) harnessenv.WakeTurn {
	e.wakers.mu.Lock()
	record, ok := e.cachedAppBoardTurn(agent)
	e.wakers.mu.Unlock()
	var turn harnessenv.WakeTurn
	if ok {
		turn = harnessenv.WakeTurn{TurnActivity: record.activity, StartedAt: record.startedAt}
	}
	if watch := e.senderWakeWatches[agent.ID]; watch != nil && e.acceptedContactMatches(watch.fence, agent) {
		observed := watch.turn
		if watch.cancel == nil {
			observed.OpenToolCallAt = time.Time{}
		}
		if observed.ObservedAt.After(turn.ObservedAt) {
			return observed
		}
		// A newer bounded board read may not reach a long turn's start.
		// Unknown is not a terminal boundary, nor does it erase a verified
		// surviving-app/open-call observation of the same running turn.
		compatible := turn.State == "" || turn.State == harnessenv.TurnUnknown ||
			turn.State == harnessenv.TurnInProgress && turn.StartedAt.Equal(observed.StartedAt)
		if compatible && e.recentWakeTurn(observed, time.Now()) {
			return observed
		}
	}
	return turn
}

func retainedQueueWakeNote(issued time.Time, turn harnessenv.WakeTurn, now time.Time, active bool) string {
	text := "The last app observation retained an earlier queued wake"
	if !issued.IsZero() {
		text += " issued at " + wakeTime(issued)
	}
	switch {
	case !issued.IsZero() && turn.StartedAt.After(issued) && !turn.StartedAt.After(now):
		text += ". The thread started a turn at " + wakeTime(turn.StartedAt) + " after that wake was issued"
	case active:
		text += ". Queued input can run after the running turn that started at " + wakeTime(turn.StartedAt) + " ends"
	default:
		text += ". A later turn start is unconfirmed"
	}
	return text + ". This message's wake and read status are unconfirmed."
}
