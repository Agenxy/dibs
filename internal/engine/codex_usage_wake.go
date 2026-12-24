// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

const senderUsageWake = "wake.usage_limit"

// Derived, writer-owned and binding-scoped. Nothing here is a timer or a
// replayable promise to deliver later: another event must request a probe.
type codexUsageWake struct {
	binding  codexStartupBinding
	fence    nativeContactFence
	checking bool
	event    core.Event
	attempts int
	after    time.Time
	view     core.Result
	items    map[uint64]core.Result
	notified map[uint64]string // settled signatures survive a transient check/attempt_pending view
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
	if !e.currentUsageCause(l, c) && (r == nil || r.Outcome != core.CodexTurnError || r.Failures == 0) {
		return false
	}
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
	u.event = ev // later arrivals share this read and its single attempt
	e.captureUsageMail(l, u)
	if !u.checking {
		e.startUsageCheck(u)
	}
	return true
}

func (e *Engine) captureUsageMail(l *core.Agent, u *codexUsageWake) {
	for _, m := range e.state.Inbox(l.ID) {
		if m.State == core.MsgStatePending && !m.Consumed && e.mailBelongsTo(m, l) && u.items[m.Serial] == nil {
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
	if u.view != nil && u.view["usage_wake"] == "held" {
		v := core.Result{
			"scope": "message", "usage_wake": "released",
			"outcome": "usage-limit hold cleared by a successful turn; mail is eligible on a delivery event",
		}
		e.setUsageWakeView(l, u, v, now)
	}
	u.view = nil
}

func (e *Engine) trimUsageWakeReceipts() {
	for id, u := range e.codexUsageWakes {
		if e.currentUsageWake(e.state.Agents[id]) != u {
			delete(e.codexUsageWakes, id)
			continue
		}
		for serial := range u.items {
			if e.state.Messages[serial] == nil {
				delete(u.items, serial)
				delete(u.notified, serial)
			}
		}
		if len(u.items) == 0 && !u.checking && u.after.IsZero() {
			delete(e.codexUsageWakes, id)
		}
	}
}

func (e *Engine) usageCheckPending(l *core.Agent) core.Result {
	v := core.Result{"scope": "message", "usage_wake": "check_pending", "outcome": "usage-limit rollout check pending"}
	if r := e.codexTurnReport(l); r != nil {
		v["last_turn_failed_at"] = r.CompletedAt.UTC()
	}
	if c := e.codexTurnCauses[l.ID]; e.currentUsageCause(l, c) {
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
	if limited && e.holdUsageWake(l, u, latest, now) {
		return
	}
	if valid && !latest.Failed() {
		u.attempts, u.after = 0, time.Time{}
	}
	e.attemptUsageWake(l, u, limited, valid, now)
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
	if !now.Before(u.after) {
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
	}
}

func copyUsageView(v core.Result) core.Result {
	copy := core.Result{}
	for key, value := range v {
		copy[key] = value
	}
	return copy
}

func (e *Engine) setUsageWakeView(l *core.Agent, u *codexUsageWake, v core.Result, now time.Time) {
	u.view = v
	for id := range u.items {
		m := e.state.Messages[id]
		if m == nil {
			delete(u.items, id)
			continue
		}
		if !e.mailBelongsTo(m, l) || m.Consumed || m.State != core.MsgStatePending {
			continue
		}
		u.items[id] = v
		outcome := fmt.Sprint(v["outcome"])
		if u.notified[id] == outcome {
			continue
		}
		if u.notified == nil {
			u.notified = map[uint64]string{}
		}
		u.notified[id] = outcome
		e.replaceSenderWakeNotice(m, u.fence, outcome, senderUsageWake, time.Time{}, now)
		e.coalesceEventWake(core.Event{
			Type: senderUsageWake, Agent: "dibs", To: m.From, Serial: m.Serial, TS: now,
			Data: map[string]any{"from": "dibs", "msg_type": "notice"},
		})
	}
}

func (e *Engine) usageWakeMessageView(l *core.Agent, m *core.Message) core.Result {
	if l == nil || m == nil || m.To != l.ID {
		return nil
	}
	if u := e.currentUsageWake(l); u != nil {
		if v := u.items[m.Serial]; v != nil {
			view := copyUsageView(v)
			if m.State != core.MsgStatePending || m.Consumed {
				view["scope"], view["message_settled"] = "previous", true
				view["outcome"] = "Before this mail was read or settled: " + fmt.Sprint(view["outcome"])
			}
			return view
		}
	}
	allowed := wakeCauseAllowed(e.WakePolicy(), core.ClassifyWake("message.sent", m, false))
	if c := e.codexTurnCauses[l.ID]; e.currentUsageCause(l, c) && e.queueWakeEligible(l) &&
		m.State == core.MsgStatePending && !m.Consumed && allowed {
		return e.usageCheckPending(l)
	}
	return nil
}

// Runs off the writer after the actual adapter finishes. Exact refreshed
// command keys prevent an older attempt from settling newly arrived mail.
func (e *Engine) finishUsageWakeAttempt(plan wakePlan, ok bool) {
	_, _ = e.query(e.deliveryContext(), func() core.Result {
		l := e.state.Agents[plan.agent]
		u := e.currentUsageWake(l)
		if u == nil || u.fence != plan.nativeContactFence() || u.view["usage_wake"] != "attempt_pending" {
			return nil
		}
		v := usageAttemptView(u.view, plan, ok)
		// Restrict this completion to messages actually covered by the plan.
		all := u.items
		u.items = map[uint64]core.Result{}
		for _, key := range plan.commandKeys {
			who, raw, _ := strings.Cut(strings.TrimPrefix(key, "mail:"), "\x00")
			id, _ := strconv.ParseUint(raw, 10, 64)
			if strings.HasPrefix(key, "mail:") && who == l.ID && all[id] != nil {
				u.items[id] = all[id]
			}
		}
		e.setUsageWakeView(l, u, v, time.Now())
		for id, item := range u.items {
			all[id] = item
		}
		u.items = all
		return nil
	})
}

func usageAttemptView(previous core.Result, plan wakePlan, ok bool) core.Result {
	v := copyUsageView(previous)
	if !plan.usageAttempted {
		v["usage_wake"], v["accepted"], v["outcome"] = "not_attempted", false,
			"usage-limit recovery wake not attempted: receipt/freshness preflight did not offer input"
		return v
	}
	accepted := ok && plan.usageAttempted && !plan.commandOutcome.Deferred &&
		(plan.nativeOutcome == nil || !plan.nativeOutcome.Settled)
	v["usage_wake"], v["accepted"] = "attempted", accepted
	route, result := diagnosticWakeResult(&plan, accepted)
	if plan.commandOutcome.Deferred {
		result = "deferred"
	}
	if plan.nativeOutcome != nil && plan.nativeOutcome.Settled {
		result = "settled"
	}
	v["route"], v["result"] = route, result
	if plan.nativeOutcome != nil && plan.nativeOutcome.Disposition != "" {
		v["native_delivery"] = plan.nativeOutcome.Disposition
	}
	if q := plan.queueOutcome; q != nil && q.Admission != "" {
		v["admission"], v["pending"] = q.Admission, q.Pending
	}
	v["outcome"] = "usage-limit recovery wake attempted (" + route + "): " + result +
		"; turn and read mail unconfirmed"
	return v
}
