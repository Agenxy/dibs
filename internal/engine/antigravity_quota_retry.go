// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"slices"
	"time"

	"github.com/agenxy/dibs/internal/antigravity"
	"github.com/agenxy/dibs/internal/core"
)

// Give a days-long reported hold a chance to recover without hammering the
// provider. Only a new eligible mail event may spend this interval.
const antigravityQuotaRetryInterval = time.Hour

func currentQuotaAttempt(l *core.Agent) *core.AntigravityQuotaAttempt {
	if l == nil || l.AntigravityQuotaAttempt == nil ||
		l.AntigravityQuotaAttempt.Binding != l.AntigravityBindingSerial {
		return nil
	}
	return l.AntigravityQuotaAttempt
}

func quotaAttemptCovers(a *core.AntigravityQuotaAttempt, model antigravityModelObservation) bool {
	return a != nil && model.failure.State == antigravity.ConversationQuota &&
		model.failure.Step == a.Step && model.failure.QuotaResetAt.Equal(a.ResetAt) &&
		model.failure.ModelErrorAt.Equal(a.FailedAt)
}

func quotaRetryMaySubmit(plan wakePlan, l *core.Agent, model antigravityModelObservation) bool {
	attempt := currentQuotaAttempt(l)
	return plan.quotaRetry != 0 && attempt != nil && attempt.Serial == plan.quotaRetry &&
		quotaAttemptCovers(attempt, model)
}

func (e *Engine) quotaRetryDue(
	plan wakePlan, l *core.Agent, prior, model antigravityModelObservation, now time.Time,
) bool {
	if plan.mailArrival == 0 || prior.failure.State != antigravity.ConversationQuota ||
		model.failure.State != antigravity.ConversationQuota || !prior.blocks(now) ||
		!slices.Contains(plan.commandKeys, plan.nativeProbeKey()) ||
		!slices.Contains(e.freshCommandKeys(l.ID, now), plan.nativeProbeKey()) {
		return false
	}
	last := model.failure.ModelErrorAt
	if last.IsZero() || last.After(now) {
		last = model.observedAt
	}
	if retry := currentQuotaAttempt(l); retry != nil && retry.At.After(last) {
		last = retry.At
	}
	return !last.IsZero() && now.Sub(last) >= antigravityQuotaRetryInterval
}

func quotaRetryOp(l *core.Agent, model antigravityModelObservation, actor string) *core.Op {
	return &core.Op{
		Kind: core.OpAntigravityQuotaRetry, AgentID: actor, To: l.ID, SessionID: l.CurrentSession,
		AntigravityStep: model.failure.Step, QuotaResetAt: model.failure.QuotaResetAt,
		QuotaFailedAt: model.failure.ModelErrorAt,
	}
}

func quotaRetryResult(code, msg, hint string) core.Result {
	return core.Result{"error": &core.Error{Code: code, Msg: msg, Hint: hint}}
}

// RetryAntigravityQuota gives a coordinator one explicit attempt against
// the current quota row. A repeated request cannot spend the same override.
func (e *Engine) RetryAntigravityQuota(ctx context.Context, token, ref string) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		now := time.Now()
		actor, refused := e.authObserve(token, now)
		if refused != nil {
			return refused
		}
		if !actor.IsCoordinator() {
			return core.Result{"error": core.ErrNotCoordinator}
		}
		address := &core.Op{Kind: core.OpAntigravityQuotaRetry, To: ref}
		if _, err := e.resolveAgentRefs(address); err != nil {
			return core.Result{"error": err}
		}
		return e.overrideAntigravityQuota(actor.ID, e.state.Agents[address.To], now)
	})
}

func (e *Engine) overrideAntigravityQuota(actor string, l *core.Agent, now time.Time) core.Result {
	if e.antigravityBinding(l) == 0 || e.socketOwnsDelivery(l) {
		return quotaRetryResult("E_BAD_QUOTA_RETRY", "the agent has no verified local Antigravity wake route",
			"call diagnose_wake for the agent's current binding")
	}
	model := e.antigravityModelFor(l)
	if model.failure.State != antigravity.ConversationQuota || !model.blocks(now) {
		return quotaRetryResult("E_NO_QUOTA_HOLD", "no active Antigravity quota hold was observed",
			"call diagnose_wake for the latest Antigravity result")
	}
	if attempt := currentQuotaAttempt(l); quotaAttemptCovers(attempt, model) && attempt.Actor != "" {
		return quotaRetryResult("E_QUOTA_RETRY_USED", "a coordinator already retried this quota observation",
			"call diagnose_wake for a later quota result before retrying again")
	}
	keys := e.deliveryKeysAt(l.ID, now)
	if !slices.ContainsFunc(keys, func(key string) bool { return !e.nativeUnknown[key] }) {
		return quotaRetryResult("E_NO_WAKE_MAIL", "the conversation has no outstanding wakeable mail",
			"call check_in to see whether the intended mail has been handled")
	}
	op := quotaRetryOp(l, model, actor)
	if err := e.state.Admit(op); err != nil {
		return core.Result{"error": err}
	}
	kind, from := e.oldestBlocking(l.ID)
	plan, ok := e.wakeFor(l, kind, core.Event{Type: "wake.retry", To: l.ID, Agent: from})
	if !ok {
		return quotaRetryResult("E_WAKE_PENDING", "the conversation already has a wake in progress",
			"call diagnose_wake after the current delivery finishes")
	}
	res, err := e.applyAndLedger(op, now)
	if err != nil {
		e.releaseWake(l.ID, e.wakeStamp(l.ID))
		e.wakeExitedDecision(l.ID, plan.thread, false)
		return core.Result{"error": err}
	}
	plan.quotaRetry = res["retry_serial"].(uint64)
	plan.commandOutcome.NoRetry = true
	// A known quota failure can follow an app acceptance. Re-offer its
	// unread mail while preserving the fence on ambiguous submissions.
	for _, key := range keys {
		delete(e.commandWritten, key)
	}
	e.launchWake(l, plan)
	res["wake_scheduled"] = true
	return res
}
