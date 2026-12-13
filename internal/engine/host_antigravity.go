// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"crypto/rand"
	"log/slog"
	"slices"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

const joinedAntigravityCheckTTL = 20 * time.Second

type joinedAntigravityCheck struct {
	principal           core.HostPrincipal
	request             WakeRequest
	created, activation uint64
	until               time.Time
}

// RequestJoinedAntigravityCheck records no authority from the MCP caller.
// Its own stated conversation is a candidate which the enrolled host's
// separately attached bridge must inspect before the writer binds it.
func (e *Engine) RequestJoinedAntigravityCheck(ctx context.Context, token, conversation string) {
	p, scoped := HostPrincipalFrom(ctx)
	if !scoped || !core.LooksLikeThreadID(conversation) || token == "" {
		return
	}
	_, _ = e.query(WithHostAgentToken(ctx, token), func() core.Result {
		l := e.state.AgentByToken(token)
		if !joinedAntigravityCandidate(l, p.HostID, conversation) || e.remoteHostOf(l) != p.HostID {
			return nil
		}
		e.queueJoinedAntigravityCheck(p, l)
		return nil
	})
}

// The bridge may attach after a successful check-in. Only a currently
// checked-in row can supply a candidate on attach. No app I/O runs here.
func (e *Engine) rearmJoinedAntigravityCheck(host string, l *core.Agent) {
	credential, enrolled := e.state.HostCredentials[host]
	if !enrolled || credential.Verifier == "" || l.AckedSerial == 0 ||
		!core.LooksLikeThreadID(l.CurrentSession) || !joinedAntigravityCandidate(l, host, l.CurrentSession) {
		return
	}
	principal := core.HostPrincipal{HostID: host, Generation: credential.Generation}
	e.queueJoinedAntigravityCheck(principal, l)
}

func joinedAntigravityCandidate(l *core.Agent, host, conversation string) bool {
	return l != nil && l.Agent != nil && l.Agent.HostID == host && !l.Retired() &&
		!hostedHeadlessly(l) && !invitedAgent(l) && antigravityHarness(l) &&
		l.CurrentSession == conversation && cwdOf(l) != "" && l.AntigravityBindingSerial == 0
}

func (e *Engine) queueJoinedAntigravityCheck(p core.HostPrincipal, l *core.Agent) {
	hw := &e.hostWakes
	hw.mu.Lock()
	defer hw.mu.Unlock()
	b := hw.bridges[p.HostID]
	if b == nil || !b.antigravity {
		return
	}
	if active := b.antigravityActive; active != nil && active.request.Agent == l.ID && active.matches(l, p) {
		return
	}
	// Keep one candidate per seat. Prune moved, retired or superseded seats
	// while enqueuing so churn cannot grow this attachment's backlog.
	b.antigravityQueue = slices.DeleteFunc(b.antigravityQueue, func(old joinedAntigravityCheck) bool {
		return old.request.Agent == l.ID || !old.matches(e.state.Agents[old.request.Agent], p)
	})
	b.antigravityQueue = append(b.antigravityQueue, joinedAntigravityCheck{
		principal: p, created: l.CreatedSerial, activation: l.Activation,
		request: WakeRequest{
			Host: p.HostID, Agent: l.ID, Harness: wakeHarness(l),
			Thread: l.CurrentSession, CWD: cwdOf(l), NoNavigation: true,
		},
	})
	e.drainJoinedAntigravityLocked(p.HostID, b)
}

// Caller holds the writer and the host-bridge lock. Only one read-only
// check per attachment is in flight, independently of the wake slots.
func (e *Engine) drainJoinedAntigravityLocked(host string, b *hostBridge) {
	if b.antigravityActive != nil {
		return
	}
	for len(b.antigravityQueue) > 0 {
		proof := b.antigravityQueue[0]
		if !e.state.HostPrincipalActive(proof.principal) ||
			!proof.matches(e.state.Agents[proof.request.Agent], proof.principal) {
			b.antigravityQueue = slices.Delete(b.antigravityQueue, 0, 1)
			continue
		}
		proof.request.ID = e.hostWakes.nextRequestIDLocked()
		proof.request.Attestation = rand.Text()
		proof.until = time.Now().Add(joinedAntigravityCheckTTL)
		select {
		case b.ch <- proof.request:
			b.antigravityQueue = slices.Delete(b.antigravityQueue, 0, 1)
			b.antigravityActive = &proof
			b.antigravityExpiry = time.AfterFunc(joinedAntigravityCheckTTL, func() {
				e.expireJoinedAntigravityCheck(host, b, proof.request.ID)
			})
		default:
			// The slot can still contain an expired challenge. Its eventual
			// report or a replacement attachment makes room to drain again.
		}
		return
	}
}

func (e *Engine) drainJoinedAntigravity(host string) {
	hw := &e.hostWakes
	hw.mu.Lock()
	defer hw.mu.Unlock()
	if b := hw.bridges[host]; b != nil {
		e.drainJoinedAntigravityLocked(host, b)
	}
}

func (e *Engine) expireJoinedAntigravityCheck(host string, bridge *hostBridge, id uint64) {
	_, _ = e.query(e.deliveryContext(), func() core.Result {
		hw := &e.hostWakes
		hw.mu.Lock()
		defer hw.mu.Unlock()
		if hw.bridges[host] == bridge && bridge.antigravityActive != nil && bridge.antigravityActive.request.ID == id {
			bridge.clearJoinedAntigravityCheck()
			e.drainJoinedAntigravityLocked(host, bridge)
		}
		return nil
	})
}

func (b *hostBridge) clearJoinedAntigravityCheck() {
	if b.antigravityExpiry != nil {
		b.antigravityExpiry.Stop()
	}
	b.antigravityActive, b.antigravityExpiry = nil, nil
}

func (p joinedAntigravityCheck) matches(l *core.Agent, principal core.HostPrincipal) bool {
	req := p.request
	return p.principal == principal && joinedAntigravityCandidate(l, req.Host, req.Thread) &&
		l.CreatedSerial == p.created && l.Activation == p.activation &&
		cwdOf(l) == req.CWD && wakeHarness(l) == req.Harness
}

func (e *Engine) completeJoinedAntigravityCheck(p core.HostPrincipal, result WakeResult) bool {
	proof, ok := e.takeJoinedAntigravityCheck(p, result)
	if !ok {
		return false
	}
	l := e.state.Agents[proof.request.Agent]
	if !result.OK || !proof.matches(l, p) || e.remoteHostOf(l) != p.HostID {
		return true // legitimate receipt, no binding
	}
	op := &core.Op{
		Kind: core.OpAntigravityBinding, Token: l.Token, SessionID: proof.request.Thread, HostPrincipal: p,
	}
	if e.state.Admit(op) != nil {
		return false
	}
	if _, err := e.applyAndLedger(op, time.Now()); err != nil {
		slog.Warn("could not record joined Antigravity proof", "agent", l.ID, "err", err)
		return false
	}
	if e.hasBlockingMail(l.ID) {
		e.retryWakeDecision(l.ID)
	}
	return true
}

func (e *Engine) takeJoinedAntigravityCheck(p core.HostPrincipal, result WakeResult) (joinedAntigravityCheck, bool) {
	hw := &e.hostWakes
	hw.mu.Lock()
	defer hw.mu.Unlock()
	b := hw.bridges[p.HostID]
	if b == nil {
		return joinedAntigravityCheck{}, false
	}
	proof := b.antigravityActive
	if proof == nil || proof.principal != p || proof.request.ID != result.ID ||
		proof.request.Attestation != result.Attestation {
		return joinedAntigravityCheck{}, false
	}
	b.clearJoinedAntigravityCheck()
	return *proof, time.Now().Before(proof.until)
}

func (e *Engine) joinedAntigravityWakeNote(l *core.Agent) string {
	note := "Stored in the mailbox for " + l.ID + "."
	if joinedAntigravityBinding(l) == 0 {
		return note + " No verified Antigravity conversation for the joined host. Check in from the destination desktop."
	}
	if _, available := e.hostRouteFor(l); !available {
		return note + " Its joined host has no Antigravity-capable bridge. Run dibs doctor on that machine."
	}
	return note + " Its joined host can attempt native Antigravity input. App acceptance and mail reads are unconfirmed."
}
