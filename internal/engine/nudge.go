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

const nudgeOutcome = "wake.nudge_outcome"

// Derived and writer-owned: a daemon restart permits another explicit nudge.
// Binding and route fences still prevent reusing a receipt on a different seat.
type usageNudge struct {
	id       string
	binding  codexStartupBinding
	fence    nativeContactFence
	failure  time.Time
	started  bool
	settled  bool
	ordinary bool
	callers  map[string]*nudgeCaller
	view     core.Result
}

type nudgeCaller struct {
	created  uint64
	notified bool
}

// Nudge skips only a usage backoff, never ordinary delivery's safety gates.
// The bounded rollout check and adapter run outside the single writer.
func (e *Engine) Nudge(ctx context.Context, token, ref string) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		now := time.Now()
		actor, refused := e.authObserve(token, now)
		if refused != nil {
			return refused
		}
		address := &core.Op{To: ref}
		if _, err := e.resolveAgentRefs(address); err != nil {
			return core.Result{"error": err}
		}
		return e.nudgeSeat(actor, e.state.Agents[address.To], now)
	})
}

func (e *Engine) nudgeSeat(actor, seat *core.Agent, now time.Time) core.Result {
	mail, own := e.nudgeMail(seat, actor)
	n := e.currentUsageNudge(seat)
	report := e.codexTurnReport(seat)
	repeat := nudgeRepeat(n, report)
	known := nudgeKnownCaller(n, actor)
	readReceipt := known && repeat
	allowed := actor.IsCoordinator() || e.isTheHuman(actor.ID) || own || readReceipt
	if !allowed {
		return quotaRetryResult("E_NUDGE_FORBIDDEN", "only the person, a coordinator or an unread sender may nudge",
			"send wakeable mail to this seat first, or ask a coordinator to call nudge")
	}
	if refused := e.nudgeRouteRefusal(seat); refused != nil {
		return refused
	}
	if mail == nil && !readReceipt {
		return quotaRetryResult("E_NO_WAKE_MAIL", "there is no unread wakeable mail to deliver",
			"call check_in; nudge cannot re-offer already read mail or an announced FYI")
	}
	if repeat {
		e.addNudgeCaller(n, actor, now)
		v := copyUsageView(n.view)
		v["deduplicated"] = true
		return v
	}
	if !e.nudgeHasHold(seat, report) {
		return quotaRetryResult("E_NO_USAGE_HOLD", "no current usage-limit hold is available to nudge",
			"call diagnose_wake; model refusals require review with the operator, not a nudge")
	}
	return e.beginNudge(actor, seat, mail, report, now)
}

func nudgeRepeat(n *usageNudge, report *core.CodexTurnReport) bool {
	return n != nil && (!n.settled || n.view["status"] != "not_attempted" &&
		report != nil && n.failure.Equal(report.CompletedAt))
}

func nudgeKnownCaller(n *usageNudge, actor *core.Agent) bool {
	return n != nil && n.callers[actor.ID] != nil && n.callers[actor.ID].created == actor.CreatedSerial
}

func (e *Engine) nudgeRouteRefusal(seat *core.Agent) core.Result {
	if e.queueWakeEligible(seat) {
		return nil
	}
	hint := "call diagnose_wake for the seat's current route"
	if surfaceOf(seat) == harnessenv.AntigravityApp || wakeHarness(seat) == "antigravity" {
		hint = "call retry_antigravity_quota for this Antigravity seat"
	}
	return quotaRetryResult("E_BAD_NUDGE", "this seat has no verified local ChatGPT app route", hint)
}

func (e *Engine) nudgeHasHold(seat *core.Agent, report *core.CodexTurnReport) bool {
	return report != nil && report.Outcome == core.CodexTurnError && report.Failures != 0 &&
		e.currentUsageCause(seat, e.codexTurnCauses[seat.ID])
}

func (e *Engine) beginNudge(
	actor, seat *core.Agent, mail *core.Message, report *core.CodexTurnReport, now time.Time,
) core.Result {
	u := e.ensureUsageWake(seat)
	n := &usageNudge{
		id:      fmt.Sprintf("%d-%d-%d", seat.CreatedSerial, report.CompletedAt.UnixNano(), now.UnixNano()),
		binding: u.binding, fence: u.fence, failure: report.CompletedAt,
		callers: map[string]*nudgeCaller{},
	}
	n.view = e.usageCheckPending(seat)
	n.view["scope"] = "agent"
	n.view["ok"], n.view["nudge_id"], n.view["agent"], n.view["status"] = true, n.id, seat.ID, "check_pending"
	if e.codexUsageNudges == nil {
		e.codexUsageNudges = map[string]*usageNudge{}
	}
	e.codexUsageNudges[seat.ID] = n
	e.addNudgeCaller(n, actor, now)
	u.event = core.Event{
		Type: "message.sent", To: seat.ID, Agent: mail.From, Serial: mail.Serial, Data: mail.WakeMailData(),
	}
	e.captureUsageMail(seat, u)
	if !u.checking {
		e.startUsageCheck(u)
	}
	return copyUsageView(n.view)
}

func (e *Engine) nudgeMail(seat, actor *core.Agent) (*core.Message, bool) {
	if seat == nil || seat.Retired() {
		return nil, false
	}
	var first *core.Message
	own := false
	for _, m := range e.state.Inbox(seat.ID) {
		if !e.state.UnreadMailboxMail(m, seat.ID) ||
			!wakeCauseAllowed(e.WakePolicy(), core.ClassifyWake("message.sent", m, false)) {
			continue
		}
		if first == nil {
			first = m
		}
		allowed, _ := core.MessageAccess(m.Serial, m, actor)
		own = own || (m.From == actor.ID && allowed)
	}
	return first, own
}

func (e *Engine) currentUsageNudge(seat *core.Agent) *usageNudge {
	if seat == nil {
		return nil
	}
	n := e.codexUsageNudges[seat.ID]
	if n == nil || !e.codexStartupBindingCurrent(n.binding, seat) || !e.acceptedContactMatches(n.fence, seat) {
		return nil
	}
	return n
}

func (e *Engine) addNudgeCaller(n *usageNudge, actor *core.Agent, now time.Time) {
	if caller := n.callers[actor.ID]; caller == nil || caller.created != actor.CreatedSerial {
		n.callers[actor.ID] = &nudgeCaller{created: actor.CreatedSerial}
	}
	slog.Info("usage-limit nudge requested", "agent", n.binding.agent, "requested_by", actor.ID,
		"nudge_id", n.id, "status", n.view["status"])
	if n.settled {
		e.notifyNudgeCallers(n, now)
	}
}
