// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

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
		if !e.senderWakeMail(l, m) {
			continue
		}
		item := v
		if awaitingUsageFYI(m) {
			item = e.usageFYIWaiting(l)
		}
		u.items[id] = item
		outcome := fmt.Sprint(item["outcome"])
		if u.settled[id] == outcome {
			continue
		}
		if u.settled == nil {
			u.settled = map[uint64]string{}
		}
		u.settled[id] = outcome
		if u.notified == nil {
			u.notified = map[uint64]string{}
		}
		episode := wakeTime(u.episode)
		held := item["usage_wake"] == "held" && u.notified[id] != episode
		kind := senderWakeOutcome // release/attempt/news stays passive
		if held {
			kind, u.notified[id] = senderUsageWake, episode
		}
		e.replaceSenderWakeNotice(m, u.fence, outcome, kind, time.Time{}, now)
		if !held {
			continue
		}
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
	if e.awaitingUsageFYIFor(l, m) {
		return e.usageFYIWaiting(l)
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
	if e.commandWritten["mail:"+noticeKey(l.ID, m.Serial)] {
		return nil // an actual ordinary input is not a pending usage check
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
		if !plan.usageAttempted {
			if plan.usageBudget != nil && !e.refundUsageBudget(l, plan.usageBudget) {
				return nil // a superseded preflight cannot rewrite the newer attempt's view either
			}
		}
		if u == nil || u.fence != plan.nativeContactFence() || u.view["usage_wake"] != "attempt_pending" {
			return nil
		}
		v := usageAttemptView(u.view, plan, ok)
		if !plan.usageAttempted {
			usageBudgetBoundary(v, u)
			if plan.usageBudget != nil {
				plan.commandKeys = plan.usageBudget.keys
			}
		}
		e.settleUsageAttemptMail(l, u, v, plan.commandKeys)
		return nil
	})
}

// Restrict this completion to messages actually covered by the plan. Mail
// arriving during the adapter keeps its own pending check/receipt state.
func (e *Engine) settleUsageAttemptMail(l *core.Agent, u *codexUsageWake, v core.Result, keys []string) {
	all := u.items
	u.items = map[uint64]core.Result{}
	for _, key := range keys {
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
