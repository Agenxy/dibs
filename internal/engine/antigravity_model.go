// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/antigravity"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/humanask"
)

// The measured automatic sequence had delays up to 3m37s. A retry row left
// behind by an app that stopped updating must not suppress wakes indefinitely.
const antigravityRetryEvidenceFor = 5 * time.Minute

type antigravityModelObservation struct {
	binding    uint64
	session    string
	failure    antigravity.ConversationObservation
	observedAt time.Time
	recovered  bool
}

func (m antigravityModelObservation) blocks(now time.Time) bool {
	switch m.failure.State {
	case antigravity.ConversationQuota:
		return now.Before(m.failure.QuotaResetAt)
	case antigravity.ConversationRetry:
		at := m.failure.ModelErrorAt
		return !at.IsZero() && !now.Before(at) && now.Sub(at) < antigravityRetryEvidenceFor
	case antigravity.ConversationUnknown, antigravity.ConversationBusy, antigravity.ConversationQuiet,
		antigravity.ConversationApproval, antigravity.ConversationUnavailable:
		return false
	}
	return false
}

func (e *Engine) antigravityModelFor(l *core.Agent) antigravityModelObservation {
	model := e.cachedAntigravityModel(l)
	if model.recovered {
		return antigravityModelObservation{}
	}
	return model
}

func (e *Engine) cachedAntigravityModel(l *core.Agent) antigravityModelObservation {
	if l == nil {
		return antigravityModelObservation{}
	}
	m := e.antigravityModels[l.ID]
	if binding := e.antigravityBinding(l); binding != 0 && binding == m.binding && l.CurrentSession == m.session {
		return m
	}
	return antigravityModelObservation{}
}

func (e *Engine) antigravityModelView(l *core.Agent, now time.Time) core.Result {
	m := e.antigravityModelFor(l)
	if !m.blocks(now) && m.failure.State != antigravity.ConversationUnavailable {
		return nil
	}
	view := core.Result{"route": antigravityRoute, "outcome": string(m.failure.State)}
	if !m.failure.QuotaResetAt.IsZero() {
		view["retry_after"] = m.failure.QuotaResetAt
	}
	if attempt := currentQuotaAttempt(l); quotaAttemptCovers(attempt, m) {
		view["last_retry_at"] = attempt.At
	}
	return view
}

func (e *Engine) pruneAntigravityModels(now time.Time) {
	for id := range e.antigravityModels {
		model := e.cachedAntigravityModel(e.state.Agents[id])
		if model.failure.State != antigravity.ConversationUnavailable && !model.blocks(now) {
			delete(e.antigravityModels, id)
		}
	}
}

// Keep the cleared row on this binding until it expires. A later read of
// the same immutable snapshot must not resurrect the hold.
func (m antigravityModelObservation) clearedBy(contact contactEvidence) bool {
	if m.failure.State != antigravity.ConversationQuota || m.binding == 0 || contact.binding != m.binding {
		return false
	}
	failedAt := m.failure.ModelErrorAt
	if failedAt.IsZero() {
		failedAt = m.observedAt
	}
	return contact.at.After(failedAt)
}

func (e *Engine) rememberAntigravityModel(
	l *core.Agent, observation antigravity.ConversationObservation, now time.Time,
) {
	if !observation.Stable {
		return
	}
	previous := e.cachedAntigravityModel(l)
	switch observation.State {
	case antigravity.ConversationQuota, antigravity.ConversationRetry, antigravity.ConversationUnavailable:
		if e.antigravityModels == nil {
			e.antigravityModels = map[string]antigravityModelObservation{}
		}
		model := antigravityModelObservation{
			binding: e.antigravityBinding(l), session: l.CurrentSession, failure: observation, observedAt: now,
		}
		if previous.failure == observation {
			model.observedAt = previous.observedAt
			model.recovered = previous.recovered
		}
		contact := e.contact[l.ID]
		model.recovered = model.recovered || contact.created == l.CreatedSerial && model.clearedBy(contact)
		e.antigravityModels[l.ID] = model
	case antigravity.ConversationQuiet, antigravity.ConversationApproval, antigravity.ConversationBusy:
		if previous.failure.State == antigravity.ConversationQuota {
			progress := observation.State != antigravity.ConversationBusy || observation.Progress
			if progress && observation.Step > previous.failure.Step {
				previous.recovered = true
				e.antigravityModels[l.ID] = previous
			}
		} else if observation.State != antigravity.ConversationBusy {
			delete(e.antigravityModels, l.ID)
		}
	case antigravity.ConversationUnknown:
	}
}

func (e *Engine) inspectAntigravityWake(
	ctx context.Context, plan wakePlan, agent string,
) (antigravity.ConversationState, uint64, error) {
	observation := antigravity.ObserveConversation(ctx, plan.thread)
	res, err := e.query(ctx, func() core.Result {
		l := e.state.Agents[agent]
		if !e.antigravityWakeMatches(plan, l) {
			return nil
		}
		now := time.Now()
		prior := e.antigravityModelFor(l)
		e.rememberAntigravityModel(l, observation, now)
		e.applyAntigravityContactObservation(plan, agent, observation)
		model := e.antigravityModelFor(l)
		if !model.blocks(now) || quotaRetryMaySubmit(plan, l, model) {
			return nil
		}
		if e.quotaRetryDue(plan, l, prior, model, now) {
			op := quotaRetryOp(l, model, "")
			if err := e.state.Admit(op); err != nil {
				return core.Result{"error": err}
			}
			res, err := e.applyAndLedger(op, now)
			if err != nil {
				return core.Result{"error": err}
			}
			return res
		}
		e.reportAntigravityQuota(l, model.failure, now)
		return core.Result{"blocked": model.failure.State}
	})
	blocked, _ := res["blocked"].(antigravity.ConversationState)
	retry, _ := res["retry_serial"].(uint64)
	return blocked, retry, err
}

func (e *Engine) reportAntigravityQuota(
	l *core.Agent, observation antigravity.ConversationObservation, now time.Time,
) {
	if observation.State != antigravity.ConversationQuota || !now.Before(observation.QuotaResetAt) {
		return
	}
	for _, m := range e.state.Inbox(l.ID) {
		if unreadAntigravityContact(m) && e.mailBelongsTo(m, l) {
			e.recordAntigravityContact(&core.Op{
				Kind: core.OpAntigravityQuotaContact, MsgSerial: m.Serial,
				SessionID: l.CurrentSession, QuotaResetAt: observation.QuotaResetAt,
			}, l.ID, now)
		}
	}
}

func (e *Engine) antigravityQuotaNotice(c *core.ContactEscalation) HumanNotice {
	names := make([]string, 0, len(c.Quota.Seats))
	for _, seat := range c.Quota.Seats {
		names = append(names, e.agentName(seat))
	}
	return HumanNotice{
		Serial: c.Serial, Type: "contact", Node: e.state.NodeID,
		Contact: &humanask.Contact{
			Recipient: strings.Join(names, ", "), Sender: "Dibs", Kind: "model quota exhausted",
			Message: c.OldestSerial, Count: c.Count,
			OpenHint: contactFailureHint(c) + " Change the model or plan to resume before the reset. " +
				"After quota returns, a coordinator can call retry_antigravity_quota for the affected agent.",
		},
	}
}
