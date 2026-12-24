// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/agenxy/dibs/internal/core"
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
		plan.nudge = n
		plan.commandOutcome.NoRetry = true
	}
	return plan
}

func (e *Engine) settleNudgeWithoutAttempt(l *core.Agent, outcome string) {
	if n := e.currentUsageNudge(l); n != nil && !n.settled && !n.started {
		e.settleNudge(n, core.Result{"status": "not_attempted", "accepted": false, "outcome": outcome}, time.Now())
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
		v := usageAttemptView(n.view, plan, ok)
		v["status"] = v["usage_wake"]
		if n.ordinary {
			v["ordinary_path"] = true
			v["outcome"] = "fresh evidence selected ordinary delivery; " + fmt.Sprint(v["outcome"])
		}
		e.settleNudge(n, v, time.Now())
		return nil
	})
}

func (e *Engine) settleNudge(n *usageNudge, v core.Result, now time.Time) {
	if n.settled {
		return
	}
	for key, value := range v {
		n.view[key] = value
	}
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
		e.settleNudge(n, core.Result{
			"status": "not_attempted", "accepted": false,
			"outcome": "binding or route changed before the nudge settled",
		}, time.Now())
	}
}
