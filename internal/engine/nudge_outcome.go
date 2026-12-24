// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

func (e *Engine) nudgeSkipsBackoff(l *core.Agent) bool {
	n := e.currentUsageNudge(l)
	return n != nil && !n.settled && !n.started
}

func (e *Engine) nudgeOwnsCallerOutcome(agent, caller string) bool {
	n := e.currentUsageNudge(e.state.Agents[agent])
	if n == nil || n.settled {
		return false
	}
	c := n.callers[caller]
	actor := e.state.Agents[caller]
	return c != nil && actor != nil && actor.CreatedSerial == c.created
}

func (e *Engine) attachNudge(l *core.Agent, plan wakePlan) wakePlan {
	if n := e.currentUsageNudge(l); n != nil && !n.settled && !n.started {
		n.started = true
		n.ordinary = n.ordinary || !e.nudgeHasHold(l, e.codexTurnReport(l))
		plan.nudge = n
		plan.commandOutcome.NoRetry = true
	}
	return plan
}

func (e *Engine) settleNudgeWithoutAttempt(l *core.Agent, outcome string) {
	if n := e.currentUsageNudge(l); n != nil && !n.settled && !n.started {
		v := e.nudgeReceiptBase(l, n)
		v["status"], v["accepted"], v["outcome"] = "not_attempted", false, outcome
		e.settleNudge(n, v, time.Now())
	}
}

func (e *Engine) finishNudgeAttempt(plan wakePlan, ok bool) {
	_, _ = e.query(e.deliveryContext(), func() core.Result {
		n := plan.nudge
		if n == nil || n.settled {
			return nil
		}
		// An activation may have replaced the map entry. This plan still owes
		// its original callers the actual result; settling its own pointer
		// cannot overwrite the new binding's independent receipt.
		v := usageAttemptView(e.nudgeReceiptBase(e.state.Agents[n.binding.agent], n), plan, ok)
		v["status"] = v["usage_wake"]
		if n.ordinary {
			v["ordinary_path"] = true
			v["outcome"] = "fresh evidence selected ordinary delivery; " +
				strings.ReplaceAll(fmt.Sprint(v["outcome"]), "usage-limit recovery wake", "ordinary wake")
		}
		e.settleNudge(n, v, time.Now())
		return nil
	})
}

func (e *Engine) settleNudge(n *usageNudge, v core.Result, now time.Time) {
	if n.settled {
		return
	}
	n.view = copyUsageView(v)
	n.view["ok"], n.view["nudge_id"], n.view["agent"], n.view["scope"] = true, n.id, n.binding.agent, "agent"
	n.view["observed_failure_at"] = n.failure.UTC()
	delete(n.view, "usage_wake")
	delete(n.view, "wake_check")
	n.settled = true
	e.notifyNudgeCallers(n, now)
}

func (e *Engine) notifyNudgeCallers(n *usageNudge, now time.Time) {
	for id, caller := range n.callers {
		actor := e.state.Agents[id]
		if caller.notified || actor == nil || actor.Retired() || actor.CreatedSerial != caller.created {
			continue
		}
		caller.notified = true
		text := fmt.Sprintf("Nudge %s: %s; target %s. Turn started and mail read are unconfirmed.",
			n.id, n.view["outcome"], n.binding.agent)
		e.pushNoticeKind(id, text, e.state.Serial, 0, false, now, nudgeOutcome)
		e.coalesceEventWake(core.Event{
			Type: nudgeOutcome, Agent: "dibs", To: id, TS: now,
			Data: map[string]any{"from": "dibs", "msg_type": "notice"},
		})
		slog.Info("usage-limit nudge settled", "agent", n.binding.agent, "requested_by", id,
			"nudge_id", n.id, "status", n.view["status"], "outcome", n.view["outcome"])
	}
}

func (e *Engine) staleNudge(u *codexUsageWake) {
	if n := e.codexUsageNudges[u.binding.agent]; n != nil && n.fence == u.fence && !n.settled && !n.started {
		reason := "binding or route changed before the nudge settled"
		if e.currentUsageNudge(e.state.Agents[u.binding.agent]) == n {
			reason = "newer own evidence superseded the nudge's usage check before any input"
		}
		e.settleNudge(n, core.Result{
			"status": "not_attempted", "accepted": false,
			"outcome": reason,
		}, time.Now())
	}
}

func (e *Engine) nudgeReceiptBase(l *core.Agent, n *usageNudge) core.Result {
	v := core.Result{}
	if n.ordinary {
		v["ordinary_path"] = true
	} else if e.codexStartupBindingCurrent(n.binding, l) && e.acceptedContactMatches(n.fence, l) {
		e.decorateCodexTurnFailure(v, l)
	}
	return v
}

func (e *Engine) nudgeView(l *core.Agent) core.Result {
	if n := e.currentUsageNudge(l); n != nil {
		return copyUsageView(n.view)
	}
	return nil
}

func (e *Engine) decorateLastNudge(out core.Result, l *core.Agent) {
	if n := e.nudgeView(l); n != nil {
		out["last_nudge"] = n
	}
}

func (e *Engine) refuseNudgeEvidence(
	l *core.Agent, u *codexUsageWake, latest harnessenv.WakeTurnCompletion, valid bool,
) bool {
	if !valid || latest.Outcome != core.CodexTurnModelRefusal || !e.nudgeSkipsBackoff(l) {
		return false
	}
	e.retireUsageHeldNotices(u)
	delete(e.codexUsageWakes, l.ID)
	e.settleNudgeWithoutAttempt(l, "fresh evidence reports a model refusal; "+core.CodexRefusalHint)
	return true
}

func (e *Engine) trimUsageNudges() {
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
}
