// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"cmp"
	"slices"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

// The observer already checked the exact binding. A newer non-usage failure
// retires stale usage state; ordinary errors resume ordinary delivery, while
// refusals do not. Only success can fund another app seat's recovery attempt.
func (e *Engine) usageTurnObserved(l *core.Agent, turn harnessenv.WakeTurn, now time.Time) {
	latest := turn.Completed[0]
	if !e.queueWakeEligible(l) || !e.ownsHost(l) ||
		latest.StartedAt.IsZero() || latest.CompletedAt.Before(latest.StartedAt) || latest.CompletedAt.After(now) {
		return
	}
	if latest.Outcome == core.CodexTurnModelRefusal ||
		latest.Outcome == core.CodexTurnError && latest.Cause != harnessenv.CodexCauseUsageLimit {
		e.retireUsageFailure(l, latest)
		return // neither failure is success or funds a peer recovery attempt
	}
	if latest.Outcome != core.CodexTurnSucceeded {
		return
	}
	binding := startupCodexBinding(l, "")
	if !latest.CompletedAt.After(e.codexUsageSignals[binding]) {
		return
	}
	if e.codexUsageSignals == nil {
		e.codexUsageSignals = map[codexStartupBinding]time.Time{}
	}
	e.codexUsageSignals[binding] = latest.CompletedAt
	if u := e.currentUsageWake(l); u != nil && u.recovered {
		delete(e.codexUsageWakes, l.ID)
		if ev, ok := e.usagePendingEvent(l); ok {
			e.maybeWake(ev)
		}
	}
	e.reconsiderUsagePeerAfter(l, now, latest.CompletedAt)
}

func (e *Engine) retireUsageFailure(l *core.Agent, latest harnessenv.WakeTurnCompletion) {
	r := e.codexTurnReport(l)
	if r == nil || r.Outcome != latest.Outcome || !r.CompletedAt.Equal(latest.CompletedAt) {
		return // a delayed old observation cannot clear a newer usage failure
	}
	u := e.currentUsageWake(l)
	ordinary := latest.Outcome == core.CodexTurnError
	if u == nil || ordinary && u.episode.IsZero() && !u.probe && !u.recovered {
		return // do not cancel a fresh ordinary terminal check on re-observation
	}
	e.retireUsageHeldNotices(u)
	delete(e.codexUsageWakes, l.ID)
	if !ordinary {
		e.settleNudgeWithoutAttempt(l, "newer own evidence reports a model refusal; "+core.CodexRefusalHint)
	}
	if ordinary {
		// A hold opened by an accepted failure has no captured send event.
		// Use current unread mail, not u.event, and keep ordinary retry rules.
		if ev, ok := e.usagePendingEvent(l); ok {
			e.maybeWakeChecked(ev, true)
		}
	}
}

func (e *Engine) reconsiderUsagePeer(source *core.Agent, now time.Time) {
	e.reconsiderUsagePeerAfter(source, now, time.Time{})
}

// A real Stop receipt may reconsider at most one due held seat, on this
// same local app host. Stable oldest-boundary order prevents a map-order herd.
func (e *Engine) reconsiderUsagePeerAfter(source *core.Agent, now, success time.Time) {
	if !e.queueWakeEligible(source) || !e.ownsHost(source) {
		return
	}
	var due []string
	for id, u := range e.codexUsageWakes {
		l := e.state.Agents[id]
		if !e.usagePeerDue(source.ID, l, u, now, success) {
			continue
		}
		if _, pending := e.usagePendingEvent(l); pending {
			due = append(due, id)
		}
	}
	slices.SortFunc(due, func(a, b string) int {
		if n := e.codexUsageWakes[a].after.Compare(e.codexUsageWakes[b].after); n != 0 {
			return n
		}
		return cmp.Compare(a, b)
	})
	if len(due) != 0 {
		ev, _ := e.usagePendingEvent(e.state.Agents[due[0]])
		e.maybeWake(ev) // the held seat still owes its OWN fresh rollout check
	}
}

func (e *Engine) usagePeerDue(source string, l *core.Agent, u *codexUsageWake, now, success time.Time) bool {
	return e.currentUsageWake(l) == u && l.ID != source && !u.checking && u.view["usage_wake"] == "held" &&
		!u.after.After(now) && (success.IsZero() || success.After(u.episode))
}

func (e *Engine) usagePendingEvent(l *core.Agent) (core.Event, bool) {
	for _, m := range e.state.Inbox(l.ID) {
		if e.state.UnreadMailboxMail(m, l.ID) && e.mailBelongsTo(m, l) {
			return core.Event{
				Type: "message.sent", To: l.ID, Agent: m.From, Serial: m.Serial,
				Data: map[string]any{"from": m.From, "msg_type": m.Type, "priority": m.RequestPriority},
			}, true
		}
	}
	return core.Event{}, false
}
