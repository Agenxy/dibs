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

// The observer already checked the exact binding. A refusal retires stale
// usage state without scheduling a recovery. Only success is a recovery
// event, not a timer or proof about another app seat's account.
func (e *Engine) usageTurnObserved(l *core.Agent, turn harnessenv.WakeTurn, now time.Time) {
	latest := turn.Completed[0]
	if !e.queueWakeEligible(l) || !e.ownsHost(l) ||
		latest.StartedAt.IsZero() || latest.CompletedAt.Before(latest.StartedAt) || latest.CompletedAt.After(now) {
		return
	}
	if latest.Outcome == core.CodexTurnModelRefusal {
		e.retireUsageRefusal(l, latest)
		return // a refusal is not success and cannot fund recovery attempts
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

func (e *Engine) retireUsageRefusal(l *core.Agent, latest harnessenv.WakeTurnCompletion) {
	r := e.codexTurnReport(l)
	if r == nil || r.Outcome != core.CodexTurnModelRefusal || !r.CompletedAt.Equal(latest.CompletedAt) {
		return // a delayed old observation cannot clear a newer usage failure
	}
	if u := e.currentUsageWake(l); u != nil {
		e.retireUsageHeldNotices(u)
		delete(e.codexUsageWakes, l.ID)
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
