// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/agenxy/dibs/internal/antigravity"
	"github.com/agenxy/dibs/internal/core"
)

var watchAntigravityHub = antigravity.WatchDesktop

// Started lazily for the first local binding (or a replayed one at boot).
// Boards without Antigravity neither watch the home directory nor inspect its
// processes. This is one observer per daemon, not one watcher per agent.
func (e *Engine) startAntigravityWatch(ctx context.Context) {
	if e.antigravityWatchStarted {
		return
	}
	bound := false
	for _, l := range e.state.Agents {
		if e.antigravityBinding(l) != 0 {
			bound = true
			break
		}
	}
	if !bound {
		return
	}
	e.antigravityWatchStarted = true
	watch := watchAntigravityHub
	go func() {
		if err := watch(ctx, func(epoch string) { e.observeAntigravityHub(ctx, epoch) }); err != nil && ctx.Err() == nil {
			slog.Error("Antigravity restart observation stopped", "err", err)
			e.ReportFault(ctx, Fault{
				Kind: "antigravity-hub-watch", What: "Antigravity hub changes can no longer be observed",
				Remedy: "Restore access to the Antigravity hub descriptor directory and restart Dibs.",
			})
		}
	}()
}

type antigravityAcceptance struct {
	created, binding    uint64
	session, cwd, epoch string
	items               map[uint64]time.Time
	observed            antigravity.ConversationState
	nextCheck           time.Time
	check               *antigravityContactCheck
}

const (
	antigravityContactRecheck = 30 * time.Second
	antigravityQuietGrace     = 2 * time.Minute
)

// The writer owns the check token. A new acceptance invalidates its result
// while still reserving the existing worker until that check completes.
type antigravityContactCheck struct{ superseded bool }

func (c antigravityAcceptance) diagnostic() core.Result {
	reason := "conversation state unknown"
	switch c.observed {
	case antigravity.ConversationBusy:
		reason = "turn in progress"
	case antigravity.ConversationQuiet:
		reason = "waiting for unread mail grace"
	case antigravity.ConversationRetry:
		reason = "the model is retrying"
	case antigravity.ConversationQuota:
		reason = "model quota exhausted"
	case antigravity.ConversationUnavailable:
		reason = "the model is unavailable"
	case antigravity.ConversationApproval, antigravity.ConversationUnknown:
		// Only stable approval evidence can page.
	}
	return core.Result{"reason": reason, "next_check_at": c.nextCheck}
}

func unreadAntigravityContact(m *core.Message) bool {
	return m != nil && m.State == core.MsgStatePending && !m.Consumed && m.ContactEligible()
}

func (c antigravityAcceptance) matches(e *Engine, l *core.Agent) bool {
	return l != nil && c.created == l.CreatedSerial && c.binding == e.antigravityBinding(l) &&
		c.session == l.CurrentSession && c.cwd == cwdOf(l) && c.epoch == e.commandEpoch[l.ID]
}

// Called on the writer only after the native adapter's actual receipt. It
// records identifiers, not delivery: neither deadlines nor read prefixes move.
func (e *Engine) noteAntigravityAccepted(p wakePlan) {
	if p.antigravity == 0 {
		return
	}
	l := e.state.Agents[p.agent]
	c := antigravityAcceptance{
		created: p.createdSerial, binding: p.antigravity, session: p.session, cwd: p.cwd,
		epoch: p.commandEpoch, items: map[uint64]time.Time{},
	}
	if !c.matches(e, l) {
		return
	}
	keys := map[string]bool{}
	for _, key := range p.commandKeys {
		keys[key] = true
	}
	accepted := time.Now()
	for _, m := range e.state.Inbox(p.agent) {
		if unreadAntigravityContact(m) && e.mailBelongsTo(m, l) && keys["mail:"+noticeKey(l.ID, m.Serial)] {
			c.items[m.Serial] = accepted
		}
	}
	if len(c.items) == 0 {
		return
	}
	if e.antigravityAccepted == nil {
		e.antigravityAccepted = map[string]antigravityAcceptance{}
	}
	if prior := e.antigravityAccepted[p.agent]; !prior.nextCheck.IsZero() && prior.matches(e, l) {
		for id, accepted := range prior.items {
			if c.items[id].IsZero() {
				c.items[id] = accepted
			}
		}
		c.nextCheck, c.check, c.observed = prior.nextCheck, prior.check, prior.observed
		if c.check != nil {
			c.check.superseded = true
		}
	}
	e.antigravityAccepted[p.agent] = c
}

func (e *Engine) antigravityContactCurrent(plan wakePlan, agent string, c antigravityAcceptance) bool {
	l := e.state.Agents[agent]
	return c.matches(e, l) && c.binding == plan.antigravity && l.CurrentSession == plan.thread &&
		cwdOf(l) == plan.cwd && e.originalNativeWakeOwed(plan, agent)
}

func (e *Engine) applyAntigravityContactObservation(
	plan wakePlan, agent string, observed antigravity.ConversationObservation,
) {
	c, ok := e.antigravityAccepted[agent]
	if !ok || !c.nextCheck.IsZero() || !e.antigravityContactCurrent(plan, agent, c) {
		return
	}
	e.handleAntigravityContactObservation(agent, c, observed, time.Now())
}

func (e *Engine) handleAntigravityContactObservation(
	agent string, c antigravityAcceptance, observed antigravity.ConversationObservation, now time.Time,
) {
	e.clearAntigravityApproval(agent, c.session, observed, now)
	c.observed = observed.State
	if observed.Stable && observed.State == antigravity.ConversationQuota {
		delete(e.antigravityAccepted, agent)
		return
	}
	if observed.Stable &&
		(observed.State == antigravity.ConversationQuiet || observed.State == antigravity.ConversationApproval ||
			observed.State == antigravity.ConversationUnavailable) {
		e.escalateUnreadAntigravityAcceptance(agent, c, observed, now)
		return
	}
	c.nextCheck = now.Add(antigravityContactRecheck)
	e.antigravityAccepted[agent] = c
}

func (e *Engine) escalateUnreadAntigravityAcceptance(
	agent string, c antigravityAcceptance, observed antigravity.ConversationObservation, now time.Time,
) {
	l := e.state.Agents[agent]
	earliest := time.Time{}
	for _, id := range slices.Sorted(maps.Keys(c.items)) {
		m := e.state.Messages[id]
		accepted := c.items[id]
		delete(c.items, id)
		if !unreadAntigravityContact(m) || !e.mailBelongsTo(m, l) {
			continue
		}
		if observed.State == antigravity.ConversationUnavailable && observed.ModelErrorAt.Before(accepted) {
			c.items[id] = accepted
			earliest = now.Add(antigravityContactRecheck)
			continue
		}
		if due := accepted.Add(antigravityQuietGrace); observed.State == antigravity.ConversationQuiet && now.Before(due) {
			c.items[id] = accepted
			if earliest.IsZero() || due.Before(earliest) {
				earliest = due
			}
			continue
		}
		e.escalateAntigravityContact(agent, c.session, m, observed, now)
	}
	if len(c.items) == 0 {
		delete(e.antigravityAccepted, agent)
	} else {
		c.nextCheck = earliest
		e.antigravityAccepted[agent] = c
	}
}

func (e *Engine) escalateAntigravityContact(
	agent, session string, m *core.Message, observed antigravity.ConversationObservation, now time.Time,
) {
	op := &core.Op{Kind: core.OpContactEscalate, MsgSerial: m.Serial}
	switch {
	case observed.State == antigravity.ConversationApproval:
		op.Kind, op.SessionID, op.AntigravityStep = core.OpAntigravityApprovalContact, session, observed.ApprovalStep
		op.ContactOnce = true
	case m.ContactEscalatedAt != 0:
		return
	case observed.State == antigravity.ConversationUnavailable:
		op.Kind, op.ContactReason = core.OpContactDiagnosed, core.ContactAntigravityUnavailable
	}
	before := e.state.Serial
	e.recordAntigravityContact(op, agent, now)
	if e.state.Serial != before {
		slog.Info("Antigravity acceptance needs contact", "agent", agent, "observation", observed.State,
			"message", m.Serial)
	}
}

func (e *Engine) clearAntigravityApproval(
	agent, conversation string, observed antigravity.ConversationObservation, now time.Time,
) {
	if !observed.Stable || observed.State == antigravity.ConversationUnknown {
		return
	}
	prior := e.state.LatestAntigravityApproval(agent, conversation)
	if prior == nil || !prior.Approval.ClearedAt.IsZero() ||
		observed.State == antigravity.ConversationApproval && prior.Approval.Step == observed.ApprovalStep {
		return
	}
	e.recordAntigravityContact(&core.Op{Kind: core.OpAntigravityApprovalCleared, ContactSerial: prior.Serial}, agent, now)
}

func (e *Engine) recordAntigravityContact(op *core.Op, agent string, now time.Time) {
	switch op.Kind {
	case core.OpContactEscalate, core.OpContactDiagnosed:
		if _, err := e.recordBindingContact(e.state.Agents[agent], op, now); err != nil {
			slog.Error("could not record Antigravity conversation contact", "agent", agent, "err", err)
		}
		return
	}
	if e.state.Admit(op) == nil {
		if _, err := e.applyAndLedger(op, now); err != nil {
			slog.Error("could not record Antigravity conversation contact", "agent", agent, "err", err)
		}
	}
}

// The existing sweep rechecks held contacts off the writer. A recheck never
// submits another wake. A missing snapshot cannot establish completion.
func (e *Engine) reconsiderAntigravityContacts(now time.Time) {
	for agent, c := range e.antigravityAccepted {
		if c.nextCheck.IsZero() || c.nextCheck.After(now) || c.check != nil ||
			!c.matches(e, e.state.Agents[agent]) {
			continue
		}
		c.nextCheck, c.check = now.Add(antigravityContactRecheck), &antigravityContactCheck{}
		e.antigravityAccepted[agent] = c
		finish := e.startWakeWorker(agent, "antigravity-contact-recheck")
		go func() {
			defer finish()
			ctx := e.deliveryContext()
			state := antigravity.ObserveConversation(ctx, c.session)
			_, _ = e.query(ctx, func() core.Result {
				e.finishAntigravityContactCheck(agent, c.check, state, now)
				return nil
			})
		}()
	}
}

func (e *Engine) finishAntigravityContactCheck(
	agent string, check *antigravityContactCheck, observed antigravity.ConversationObservation, now time.Time,
) {
	c := e.antigravityAccepted[agent]
	if c.check != check || !c.matches(e, e.state.Agents[agent]) {
		return
	}
	c.check = nil
	e.antigravityAccepted[agent] = c
	if check.superseded {
		return
	}
	l := e.state.Agents[agent]
	e.rememberAntigravityModel(l, observed, now)
	e.reportAntigravityQuota(l, observed, now)
	e.handleAntigravityContactObservation(agent, c, observed, now)
}

func (e *Engine) observeAntigravityHub(ctx context.Context, epoch string) {
	_, _ = e.query(ctx, func() core.Result {
		if epoch == "" || epoch == e.antigravityHubEpoch {
			return nil
		}
		e.antigravityHubEpoch = epoch
		previous := e.restartWakes.antigravityEpoch
		now := time.Now()
		ids := make([]string, 0)
		for id, l := range e.state.Agents {
			if e.antigravityBinding(l) != 0 && !e.socketOwnsDelivery(l) {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
		for _, id := range ids {
			e.recoverAntigravityWake(e.state.Agents[id], previous, epoch, now)
		}
		if previous != epoch {
			e.restartWakes.antigravityEpoch = epoch
			e.saveRestartWakes()
		}
		return nil
	})
}

func (e *Engine) recoverAntigravityWake(l *core.Agent, previous, epoch string, now time.Time) {
	if previous == epoch {
		if !e.restartWakeOwed(l) {
			return
		}
	} else {
		if !e.unreadAntigravityMail(l) && !slices.ContainsFunc(e.takeNotices(l.ID), func(n notice) bool {
			return core.IsExpiryEvent(n.Kind) && !n.Delivered && e.socketActionableNotice(n)
		}) {
			return
		}
		if previous != "" {
			e.resetCommandIncarnation(l.ID, epoch) // invalidates old in-flight receipts too
			delete(e.antigravityAccepted, l.ID)
		} else if len(e.freshCommandKeys(l.ID, now)) == 0 {
			return // startup may already have recovered this item
		}
	}
	if !e.noteArrivalDuringWake(l.ID) {
		e.retryWakeDecision(l.ID)
	}
}

func (e *Engine) unreadAntigravityMail(l *core.Agent) bool {
	for _, m := range e.state.Inbox(l.ID) {
		if m.UnconsumedEnvelope() && !m.Consumed && m.DeliveredAt == 0 && e.mailBelongsTo(m, l) {
			return true
		}
	}
	return false
}

func (e *Engine) pruneAntigravityAccepted() {
	e.pruneAntigravityModels(time.Now())
	for id, c := range e.antigravityAccepted {
		l := e.state.Agents[id]
		if !c.matches(e, l) {
			delete(e.antigravityAccepted, id)
			continue
		}
		for serial := range c.items {
			if m := e.state.Messages[serial]; !unreadAntigravityContact(m) || !e.mailBelongsTo(m, l) {
				delete(c.items, serial)
			}
		}
		if len(c.items) == 0 {
			delete(e.antigravityAccepted, id)
		}
	}
}
