// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"crypto/rand"
	"slices"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/wakeexec"
)

// CodexHostCheck asks the app's own host to classify at most two exact
// receipts. The bridge returns classifications without transcript text.
type CodexHostCheck struct {
	Nonce string                         `json:"nonce"`
	Turns [2]harnessenv.CodexTurnReceipt `json:"turns"`
}

// CodexHostObservation reports classifications for the challenged turns.
type CodexHostObservation struct {
	Nonce string                             `json:"nonce"`
	Turns [2]harnessenv.CodexTurnObservation `json:"turns"`
}

func (e *Engine) observeJoinedCodex(
	agent string, w nativeTurnWatch, turns [2]harnessenv.CodexTurnReceipt,
) ([2]harnessenv.CodexTurnObservation, bool) {
	ctx := e.deliveryContext()
	r, err := e.query(ctx, func() core.Result {
		if !e.acceptedContactBinding(w.fence, e.state.Agents[agent], w.host) {
			return nil
		}
		return e.enqueueCodexHostCheck(agent, w, turns)
	})
	if err != nil || r == nil {
		return [2]harnessenv.CodexTurnObservation{}, false
	}
	p := r["pending"].(pendingWake)
	id := r["id"].(uint64)
	defer func() {
		e.hostWakes.mu.Lock()
		delete(e.hostWakes.pending, id)
		e.hostWakes.mu.Unlock()
	}()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case reply := <-p.ch:
		if obs := reply.CodexObservation; obs != nil {
			for i, turn := range obs.Turns {
				switch turn.Failure {
				case "", core.ContactContextFull, core.ContactCompactionFailed, core.ContactTurnsEnded:
				default:
					obs.Turns[i] = harnessenv.CodexTurnObservation{}
				}
			}
			return obs.Turns, true
		}
	case <-timer.C:
	case <-ctx.Done():
	}
	return [2]harnessenv.CodexTurnObservation{}, false
}

func (e *Engine) enqueueCodexHostCheck(
	agent string, w nativeTurnWatch, turns [2]harnessenv.CodexTurnReceipt,
) core.Result {
	hw := &e.hostWakes
	hw.mu.Lock()
	defer hw.mu.Unlock()
	b := hw.bridges[w.host]
	if b == nil || !b.codexObservation {
		return nil
	}
	for _, pending := range hw.pending {
		if pending.host == w.host && pending.codexCheck != "" {
			return nil // one check per host, independent of native input
		}
	}
	req := WakeRequest{
		ID: hw.nextRequestIDLocked(), Host: w.host, Agent: agent, Thread: w.fence.thread, NoNavigation: true,
		CodexCheck: &CodexHostCheck{Nonce: rand.Text(), Turns: turns},
	}
	p := pendingWake{host: w.host, bridge: b, codexCheck: req.CodexCheck.Nonce, ch: make(chan WakeResult, 1)}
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
		e.noteNativeTurn(p, out.TurnID, out.TurnOfferedAt, now)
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
