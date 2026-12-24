// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

const senderUsageWake = "wake.usage_limit"

// Derived, writer-owned and binding-scoped. Nothing here is a timer or a
// replayable promise to deliver later: another event must request a probe.
type codexUsageWake struct {
	binding   codexStartupBinding
	fence     nativeContactFence
	checking  bool
	probe     bool // positive limit episode, not merely an unknown terminal cause
	episode   time.Time
	recovered bool
	event     core.Event
	attempts  int
	after     time.Time
	view      core.Result
	items     map[uint64]core.Result
	notified  map[uint64]string // settled signatures survive a transient check/attempt_pending view
	settled   map[uint64]string
}

func usageProbeDelay(attempts int) time.Duration {
	return min(time.Minute<<min(max(attempts, 0), 4), 15*time.Minute)
}

// Start at most one bounded rollout read per seat. The writer snapshots only
// identity and receipt state; all filesystem discovery runs in the worker.
func (e *Engine) checkUsageWake(l *core.Agent, ev core.Event) bool {
	if !e.queueWakeEligible(l) || e.wakeContext == nil {
		return false
	}
	c := e.codexTurnCauses[l.ID]
	r := e.codexTurnReport(l)
	// Delivery news cannot buy another recovery attempt on a capped sender.
	// Real mail, terminal observations and peer Stop receipts remain events.
	if (ev.Type == senderUsageWake || ev.Type == nudgeOutcome) && e.currentUsageCause(l, c) {
		return true
	}
	if !e.currentUsageCause(l, c) && (r == nil || r.Outcome != core.CodexTurnError || r.Failures == 0) {
		return false
	}
	u := e.ensureUsageWake(l)
	u.event = ev // later arrivals share this read and its single attempt
	e.captureUsageMail(l, u)
	if !u.checking {
		e.startUsageCheck(u)
	}
	return true
}

func (e *Engine) ensureUsageWake(l *core.Agent) *codexUsageWake {
	u := e.currentUsageWake(l)
	if u == nil {
		target := e.wakeDiagnosticTarget(l)
		u = &codexUsageWake{binding: startupCodexBinding(l, ""), fence: nativeContactFence{
			created: l.CreatedSerial, session: wakeSessionOf(l), thread: threadIDOf(l),
			queueEpoch: target.queueEpoch, commandEpoch: target.commandEpoch,
		}, items: map[uint64]core.Result{}}
		if e.codexUsageWakes == nil {
			e.codexUsageWakes = map[string]*codexUsageWake{}
		}
		e.codexUsageWakes[l.ID] = u
	}
	return u
}

func (e *Engine) captureUsageMail(l *core.Agent, u *codexUsageWake) {
	for _, m := range e.state.Inbox(l.ID) {
		if e.senderWakeMail(l, m) && u.items[m.Serial] == nil {
			u.items[m.Serial] = e.usageCheckPending(l)
		}
	}
}

func (e *Engine) startUsageCheck(u *codexUsageWake) {
	u.checking = true
	finish := e.startWakeWorker(u.binding.agent, "usage-limit-rollout-check")
	go func() {
		defer finish()
		ctx, cancel := context.WithTimeout(e.wakeContext, 5*time.Second)
		turn := harnessenv.ReadRecentWakeTurn(ctx, u.binding.thread, time.Now())
		unknown := ctx.Err() != nil
		cancel()
		_, _ = e.query(e.wakeContext, func() core.Result {
			current := e.state.Agents[u.binding.agent]
			if e.currentUsageWake(current) != u {
				e.staleNudge(u)
				return nil
			}
			u.checking = false
			e.settleUsageCheck(current, u, turn, unknown, time.Now())
			return nil
		})
	}()
}

func (e *Engine) currentUsageCause(l *core.Agent, c codexTurnCause) bool {
	r := e.codexTurnReport(l)
	return r != nil && r.Failures != 0 && r.Outcome == core.CodexTurnError &&
		c.cause == harnessenv.CodexCauseUsageLimit && c.completedAt.Equal(r.CompletedAt)
}

func (e *Engine) currentUsageWake(l *core.Agent) *codexUsageWake {
	if l == nil {
		return nil
	}
	u := e.codexUsageWakes[l.ID]
	if u == nil || !e.codexStartupBindingCurrent(u.binding, l) || !e.acceptedContactMatches(u.fence, l) {
		return nil
	}
	return u
}

func (e *Engine) releaseUsageHold(agent string, now time.Time) {
	l := e.state.Agents[agent]
	u := e.currentUsageWake(l)
	if u == nil {
		return
	}
	u.after, u.attempts = time.Time{}, 0
	u.episode = time.Time{}
	if u.view != nil && u.view["usage_wake"] == "held" {
		u.recovered = true
		v := core.Result{
			"scope": "message", "usage_wake": "released",
			"outcome": "usage-limit hold cleared by a successful turn; mail is eligible on a delivery event",
		}
		e.setUsageWakeView(l, u, v, now)
	}
	u.view = nil
}

func (e *Engine) trimUsageWakeReceipts() {
	for id, n := range e.codexUsageNudges {
		if e.currentUsageNudge(e.state.Agents[id]) != n {
			if !n.started {
				e.settleNudge(n, core.Result{
					"status": "not_attempted", "accepted": false,
					"outcome": "the nudge's binding or route is no longer current",
				}, time.Now())
			}
			delete(e.codexUsageNudges, id)
		}
	}
	for binding := range e.codexUsageSignals {
		l := e.state.Agents[binding.agent]
		if l == nil || !e.codexStartupBindingCurrent(binding, l) {
			delete(e.codexUsageSignals, binding)
		}
	}
	for id, u := range e.codexUsageWakes {
		if e.currentUsageWake(e.state.Agents[id]) != u {
			delete(e.codexUsageWakes, id)
			continue
		}
		for serial := range u.items {
			if e.state.Messages[serial] == nil {
				delete(u.items, serial)
				delete(u.notified, serial)
				delete(u.settled, serial)
			}
		}
		if len(u.items) == 0 && !u.checking && u.after.IsZero() {
			delete(e.codexUsageWakes, id)
		}
	}
}

func (e *Engine) usageCheckPending(l *core.Agent) core.Result {
	v := core.Result{"scope": "previous", "wake_check": "pending", "outcome": "terminal rollout check pending"}
	if r := e.codexTurnReport(l); r != nil {
		e.decorateCodexTurnFailure(v, l)
		v["last_turn_failed_at"] = r.CompletedAt.UTC()
	}
	if c := e.codexTurnCauses[l.ID]; e.currentUsageCause(l, c) {
		v["scope"], v["usage_wake"], v["outcome"] = "message", "check_pending", "usage-limit rollout check pending"
		v["cause"], v["usage_limit_at"] = "usage_limit", c.completedAt.UTC()
		if !c.retryAt.IsZero() {
			v["stated_reset_at"] = c.retryAt.UTC()
		}
	}
	return v
}

func (e *Engine) settleUsageCheck(
	l *core.Agent, u *codexUsageWake, turn harnessenv.WakeTurn, unknown bool, now time.Time,
) {
	latest := turn.Completed[0]
	valid := e.refreshUsageEvidence(l, u, turn, unknown, now)
	limited := valid && latest.Failed() && latest.Cause == harnessenv.CodexCauseUsageLimit
	if n := e.currentUsageNudge(l); limited && n != nil && !n.started && !n.settled {
		n.failure = latest.CompletedAt // reserve the observation actually refreshed, not a stale report
	}
	if !unknown && e.usageNewerRunningTurn(l, turn, now) {
		e.resumeOrdinaryUsageCheck(l, u)
		return
	}
	if valid && !limited {
		e.resumeOrdinaryUsageCheck(l, u)
		return
	}
	if limited && e.holdUsageWake(l, u, latest, now) {
		return
	}
	e.attemptUsageWake(l, u, limited, valid, now)
}

func (e *Engine) usageNewerRunningTurn(l *core.Agent, turn harnessenv.WakeTurn, now time.Time) bool {
	prior := e.codexTurnReport(l)
	return prior != nil && turn.State == harnessenv.TurnInProgress && !turn.StartedAt.After(now) &&
		turn.StartedAt.After(prior.CompletedAt)
}

func (e *Engine) resumeOrdinaryUsageCheck(l *core.Agent, u *codexUsageWake) {
	if n := e.currentUsageNudge(l); n != nil && !n.settled {
		n.ordinary = true
	}
	e.retireUsageHeldNotices(u)
	delete(e.codexUsageWakes, l.ID)
	if !e.maybeWakeChecked(u.event, true) { // evidence checked, but NOT a usage probe
		e.settleNudgeWithoutAttempt(l, "fresh evidence selected ordinary delivery; its existing gates submitted no input")
	}
}

func (e *Engine) checkedUsagePlan(l *core.Agent, plan wakePlan, checked bool) wakePlan {
	plan.terminalChecked = checked
	u := e.currentUsageWake(l)
	plan.usageProbe = checked && u != nil && u.probe
	return e.attachNudge(l, plan)
}

func (e *Engine) refreshUsageEvidence(
	l *core.Agent, u *codexUsageWake, turn harnessenv.WakeTurn, unknown bool, now time.Time,
) bool {
	latest := turn.Completed[0]
	prior := e.codexTurnReport(l)
	valid := !unknown && latest.Outcome != "" && !latest.StartedAt.IsZero() &&
		!latest.CompletedAt.Before(latest.StartedAt) && !latest.CompletedAt.After(now) &&
		(prior == nil || !latest.CompletedAt.Before(prior.CompletedAt))
	if valid {
		// Refresh even an equal durable report: its derived cause disappears
		// on restart. A newer success clears that cause without pending mail.
		e.noteCodexTurnCause(l.ID, latest)
		e.recordCodexTurn(l, &senderWakeWatch{fence: u.fence, turn: turn}, now)
	}
	return valid
}

func (e *Engine) holdUsageWake(
	l *core.Agent, u *codexUsageWake, latest harnessenv.WakeTurnCompletion, now time.Time,
) bool {
	if u.after.IsZero() {
		u.after = latest.CompletedAt.Add(usageProbeDelay(0))
	}
	if u.episode.IsZero() {
		u.episode = latest.CompletedAt
	}
	if e.nudgeSkipsBackoff(l) || (!now.Before(u.after) && u.event.Type != senderUsageWake) {
		return false
	}
	v := e.usageCheckPending(l)
	v["usage_wake"], v["next_attempt_after"], v["requires_event"] = "held", u.after.UTC(), true
	v["outcome"] = "wake held: ChatGPT usage limit; next attempt possible after " + wakeTime(u.after) +
		"; another delivery event is required (no timer)"
	e.setUsageWakeView(l, u, v, now)
	slog.Info("ChatGPT usage-limit wake held", "agent", l.ID, "next_attempt_after", u.after, "requires_event", true)
	return true
}

func (e *Engine) attemptUsageWake(l *core.Agent, u *codexUsageWake, limited, valid bool, now time.Time) {
	// Missing/unreadable evidence never holds a wake. The retry clock only
	// constrains positively observed usage-limit failures, never uncertainty.
	u.probe = limited || (!valid && e.currentUsageCause(l, e.codexTurnCauses[l.ID]))
	if !u.probe {
		e.resumeOrdinaryUsageCheck(l, u)
		return
	}
	if limited {
		u.attempts++
		u.after = now.Add(usageProbeDelay(u.attempts))
	}
	v := e.usageCheckPending(l)
	v["usage_wake"], v["outcome"] = "attempt_pending", "usage check settled; wake attempt pending"
	if limited {
		v["next_attempt_after"] = u.after.UTC()
	}
	if !valid {
		v["rollout_evidence"] = "unknown"
	}
	u.view = v
	for id := range u.items {
		if m := e.state.Messages[id]; m != nil && m.State == core.MsgStatePending && !m.Consumed {
			u.items[id] = v
		}
	}
	if !e.maybeWakeChecked(u.event, true) {
		v = copyUsageView(v)
		v["usage_wake"], v["outcome"] = "not_attempted",
			"usage check allowed input; ordinary delivery route did not start an attempt"
		e.setUsageWakeView(l, u, v, now)
		e.settleNudgeWithoutAttempt(l, fmt.Sprint(v["outcome"]))
	}
}
