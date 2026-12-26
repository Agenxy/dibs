// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/wakeexec"
)

// CodexContactObservation carries turn metadata and an exact-queue verdict.
// The destination bridge verifies activity using its own process and rollout.
type CodexContactObservation struct {
	TurnID     string    `json:"turn_id,omitempty"`
	StartedAt  time.Time `json:"started_at,omitzero"`
	ObservedAt time.Time `json:"observed_at"`
	receivedAt time.Time
	Queue      wakeexec.QueueContactEvidence `json:"queue,omitempty"`
}

func (o CodexContactObservation) running(now time.Time) bool {
	return o.fresh(now) && !o.StartedAt.IsZero() && !o.StartedAt.After(o.ObservedAt)
}

// receivedAt is stamped by the hub only after it admits the reply within
// the lifetime of its nonce. ObservedAt and StartedAt share the app host clock.
func (o CodexContactObservation) fresh(now time.Time) bool {
	return !o.receivedAt.IsZero() && now.Sub(o.receivedAt) < contactActivityGrace
}

func (e *Engine) joinedContactBridge(host string) *hostBridge {
	e.hostWakes.mu.Lock()
	defer e.hostWakes.mu.Unlock()
	b := e.hostWakes.bridges[host]
	if b != nil && b.codexContact {
		return b
	}
	return nil
}

// A busy or saturated host gets a bounded recheck through the normal sweep.
// A bridge that never advertised contact observations keeps the existing
// delivery-unconfirmed escalation.
func (e *Engine) checkJoinedAcceptedContact(agent string, c acceptedContact, now time.Time) bool {
	if now.Before(c.checkAfter) {
		return true
	}
	b := e.joinedContactBridge(c.host)
	if b == nil {
		return false
	}
	r := e.enqueueCodexHostCheck(agent, c.host, c.fence.thread, b, CodexHostCheck{Contact: true})
	if r == nil {
		return true // retry on the next sweep when this host's observation slot is free
	}
	c.checkAfter = now.Add(contactActivityGrace)
	e.acceptedContacts[agent] = c
	e.finishJoinedContactCheck(agent, c.host, r, func(observed CodexContactObservation, at time.Time) {
		current, ok := e.acceptedContacts[agent]
		if ok && current.fence == c.fence && current.host == c.host && current.checkAfter.Equal(c.checkAfter) {
			e.considerAcceptedContactWithObservation(agent, laterContactTime(now, at), &observed)
		}
	})
	return true
}

// Check the retained input and live turn on the issuing host. The writer
// revalidates the original unread mail, binding and bridge at completion.
func (e *Engine) checkJoinedQueuedOpen(plan wakePlan, sweptAt time.Time) {
	ctx := e.deliveryContext()
	r, err := e.query(ctx, func() core.Result {
		l := e.state.Agents[plan.agent]
		if !e.queuedOpenCurrent(plan, l) {
			return nil
		}
		return e.enqueueCodexHostCheck(plan.agent, plan.host, plan.thread, nil, CodexHostCheck{
			Contact: true, QueueIssuedAt: plan.queueOutcome.IssuedAt,
		})
	})
	if err != nil {
		return
	}
	var report *CodexHostObservation
	if r != nil {
		report = e.waitCodexHostCheck(ctx, r)
	}
	_, _ = e.query(ctx, func() core.Result {
		var observed *CodexContactObservation
		if report != nil && e.currentHostBridge(plan.host, r["pending"].(pendingWake).bridge) {
			observed = report.Contact
		}
		e.finishJoinedQueuedOpen(plan, observed, laterContactTime(sweptAt, time.Now()))
		return nil
	})
}

func (e *Engine) finishJoinedQueuedOpen(plan wakePlan, observed *CodexContactObservation, now time.Time) {
	pending, ok := e.queuedOpenContacts[plan.agent]
	if !ok || !pending.checking || !sameQueuedOpen(pending.plan, plan) {
		return
	}
	l := e.state.Agents[plan.agent]
	if !e.queuedOpenCurrent(pending.plan, l) || !e.queuedContactHasWork(pending.plan, l, now) {
		delete(e.queuedOpenContacts, plan.agent)
		return
	}
	if observed == nil && e.joinedContactBridge(plan.host) == nil {
		delete(e.queuedOpenContacts, plan.agent)
		e.reportUndispatchedQueue(pending, l, core.ContactQueueStateUnknown, time.Time{}, now)
		return
	}
	evidence, started := joinedQueueEvidence(observed, now)
	if !started.IsZero() && !pending.busySince.Equal(started) {
		for _, m := range e.state.Inbox(l.ID) {
			if queuedContactMail(pending.plan, l.ID, m) {
				e.noteAppContactTurn(l, m, harnessenv.WakeTurn{StartedAt: started}, now)
			}
		}
		pending.busySince = started
		e.queuedOpenContacts[plan.agent] = pending
	}
	e.finishQueuedOpenContact(plan.agent, pending.plan, evidence, started, now)
}

func joinedQueueEvidence(observed *CodexContactObservation, now time.Time) (wakeexec.QueueContactEvidence, time.Time) {
	if observed == nil || !observed.fresh(now) {
		return wakeexec.QueueContactWait, time.Time{}
	}
	if observed.Queue != wakeexec.QueueContactGone && observed.running(now) {
		return wakeexec.QueueContactActive, observed.StartedAt
	}
	if observed.Queue > wakeexec.QueueContactActive {
		return wakeexec.QueueContactWait, time.Time{}
	}
	return observed.Queue, time.Time{}
}

func (e *Engine) finishJoinedContactCheck(
	agent, host string, request core.Result, apply func(CodexContactObservation, time.Time),
) {
	ctx := e.deliveryContext()
	bridge := request["pending"].(pendingWake).bridge
	finish := e.startWakeWorker(agent, "joined-codex-contact")
	go func() {
		defer finish()
		report := e.waitCodexHostCheck(ctx, request)
		_, _ = e.query(ctx, func() core.Result {
			if !e.currentHostBridge(host, bridge) {
				return nil
			}
			var observed CodexContactObservation
			if report != nil && report.Contact != nil {
				observed = *report.Contact
			}
			apply(observed, time.Now())
			return nil
		})
	}()
}

func (e *Engine) checkJoinedHeldContact(agent string, w *nativeTurnWatch, now time.Time) {
	if now.Before(w.contactCheckAt) {
		return
	}
	r := e.enqueueCodexHostCheck(agent, w.host, w.fence.thread, nil, CodexHostCheck{Contact: true})
	if r == nil {
		return
	}
	w.contactCheckAt = now.Add(contactActivityGrace)
	expected := *w
	e.finishJoinedContactCheck(agent, w.host, r, func(observed CodexContactObservation, at time.Time) {
		current, ok := e.nativeTurnWatches[agent]
		l := e.state.Agents[agent]
		if !ok || current != expected || !e.acceptedContactBinding(expected.fence, l, expected.host) {
			return
		}
		if observed.running(at) && observed.TurnID != current.turns[0].ID &&
			observed.TurnID != current.turns[1].ID && observed.TurnID != current.probe.ID {
			for _, m := range e.state.Inbox(l.ID) {
				if unreadContactAsk(m) && m.ContactEscalatedAt == 0 {
					e.noteAppContactTurn(l, m, harnessenv.WakeTurn{StartedAt: observed.StartedAt}, at)
				}
			}
			return
		}
		e.finishHeldTurnContact(l, &current, current.contactDeferred, at)
		e.nativeTurnWatches[agent] = current
	})
}
