// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"crypto/rand"
	"slices"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/wakeexec"
)

// CodexHostCheck asks the app's own host for a startup snapshot or for
// classifications of at most two exact receipts.
type CodexHostCheck struct {
	Nonce         string                         `json:"nonce"`
	Turns         [2]harnessenv.CodexTurnReceipt `json:"turns"`
	Startup       bool                           `json:"startup,omitempty"`
	AppEpoch      bool                           `json:"app_epoch,omitempty"`
	Contact       bool                           `json:"contact,omitempty"`
	QueueIssuedAt time.Time                      `json:"queue_issued_at,omitzero"`
}

// CodexHostObservation reports classifications for the challenged turns.
type CodexHostObservation struct {
	Nonce    string                             `json:"nonce"`
	Turns    [2]harnessenv.CodexTurnObservation `json:"turns"`
	Startup  *CodexStartupObservation           `json:"startup,omitempty"`
	AppEpoch string                             `json:"app_epoch,omitempty"`
	Contact  *CodexContactObservation           `json:"contact,omitempty"`
}

func (e *Engine) observeJoinedCodex(
	agent string, w nativeTurnWatch, turns [2]harnessenv.CodexTurnReceipt,
) ([2]harnessenv.CodexTurnObservation, bool) {
	ctx := e.deliveryContext()
	r, err := e.query(ctx, func() core.Result {
		if !e.acceptedContactBinding(w.fence, e.state.Agents[agent], w.host) {
			return nil
		}
		return e.enqueueCodexHostCheck(agent, w.host, w.fence.thread, nil, CodexHostCheck{Turns: turns})
	})
	if err != nil || r == nil {
		return [2]harnessenv.CodexTurnObservation{}, false
	}
	if obs := e.waitCodexHostCheck(ctx, r); obs != nil {
		for i, turn := range obs.Turns {
			switch turn.Failure {
			case "", core.ContactContextFull, core.ContactCompactionFailed, core.ContactTurnsEnded:
			default:
				obs.Turns[i] = harnessenv.CodexTurnObservation{}
			}
		}
		return obs.Turns, true
	}
	return [2]harnessenv.CodexTurnObservation{}, false
}

const codexHostCheckTimeout = 10 * time.Second

func (e *Engine) waitCodexHostCheck(ctx context.Context, r core.Result) *CodexHostObservation {
	p := r["pending"].(pendingWake)
	id := r["id"].(uint64)
	defer func() {
		e.hostWakes.mu.Lock()
		delete(e.hostWakes.pending, id)
		e.hostWakes.mu.Unlock()
	}()
	timer := time.NewTimer(time.Until(p.sentAt.Add(codexHostCheckTimeout)))
	defer timer.Stop()
	select {
	case reply := <-p.ch:
		return reply.CodexObservation
	case <-timer.C:
	case <-ctx.Done():
	}
	return nil
}

func (e *Engine) enqueueCodexHostCheck(
	agent, host, thread string, expected *hostBridge, check CodexHostCheck,
) core.Result {
	hw := &e.hostWakes
	hw.mu.Lock()
	defer hw.mu.Unlock()
	b := hw.bridges[host]
	if !b.acceptsCodexCheck(expected, check) {
		return nil
	}
	for _, pending := range hw.pending {
		if pending.host == host && pending.bridge == b && pending.codexCheck != "" &&
			pending.codexStartup == check.Startup && pending.codexEpoch == check.AppEpoch &&
			pending.codexContact == check.Contact {
			return nil // one check of each kind per host
		}
	}
	check.Nonce = rand.Text()
	req := WakeRequest{
		ID: hw.nextRequestIDLocked(), Host: host, Agent: agent, Thread: thread, NoNavigation: true,
		CodexCheck: &check,
	}
	p := pendingWake{
		host: host, bridge: b, codexCheck: check.Nonce, sentAt: time.Now(),
		codexStartup: check.Startup, codexEpoch: check.AppEpoch, codexContact: check.Contact,
		ch: make(chan WakeResult, 1),
	}
	select {
	case b.ch <- req:
		if hw.pending == nil {
			hw.pending = map[uint64]pendingWake{}
		}
		hw.pending[req.ID] = p
		return core.Result{"pending": p, "id": req.ID}
	default:
		return nil
	}
}

func (b *hostBridge) acceptsCodexCheck(expected *hostBridge, check CodexHostCheck) bool {
	return b != nil && b.codexObservation && (expected == nil || b == expected) &&
		(!check.Startup || b.codexStartup) && (!check.AppEpoch || b.codexEpoch) && (!check.Contact || b.codexContact)
}

func (e *Engine) noteJoinedCodexAcceptance(p wakePlan, started time.Time) {
	if e.wakeContext == nil || p.request.Surface != harnessenv.ChatGPTApp ||
		p.nativeOutcome == nil || !p.nativeOutcome.OK {
		return
	}
	out := *p.nativeOutcome
	_, _ = e.query(e.wakeContext, func() core.Result {
		if p.remoteContactProbe != 0 {
			e.noteNativeProbe(p, p.remoteContactProbe, out.TurnID, out.TurnOfferedAt)
			return nil
		}
		now := time.Now()
		e.noteNativeTurn(p, out.TurnID, out.TurnOfferedAt, started, now)
		e.noteAcceptedContact(p, started, now)
		return nil
	})
}

func (e *Engine) gateJoinedCodexContact(plan *wakePlan, l *core.Agent) bool {
	w, known := e.nativeTurnWatches[plan.agent]
	if !known || w.reason == "" || w.host != plan.host || w.fence != plan.nativeContactFence() ||
		!e.acceptedContactBinding(w.fence, l, w.host) {
		return true
	}
	e.joinNativeEpisode(l, w, time.Now())
	if plan.mailArrival > w.heldAt && slices.Contains(plan.commandKeys, plan.nativeProbeKey()) {
		plan.commandKeys = []string{plan.nativeProbeKey()}
		plan.remoteContactProbe = w.heldAt
		return true
	}
	plan.nativeOutcome = &wakeexec.NativeOutcome{NoRetry: true, Disposition: "turns_ended"}
	return false
}
