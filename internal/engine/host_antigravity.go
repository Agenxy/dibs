// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"crypto/rand"
	"log/slog"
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
	challenge := rand.Text()
	_, _ = e.query(WithHostAgentToken(ctx, token), func() core.Result {
		l := e.state.AgentByToken(token)
		if !joinedAntigravityCandidate(l, p.HostID, conversation) || e.remoteHostOf(l) != p.HostID {
			return nil
		}
		e.queueJoinedAntigravityCheck(p, l, challenge)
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
	e.queueJoinedAntigravityCheck(principal, l, rand.Text())
}

func joinedAntigravityCandidate(l *core.Agent, host, conversation string) bool {
	return l != nil && l.Agent != nil && l.Agent.HostID == host && !l.Retired() &&
		!hostedHeadlessly(l) && !invitedAgent(l) && antigravityHarness(l) &&
		l.CurrentSession == conversation && cwdOf(l) != "" && l.AntigravityBindingSerial == 0
}

func (e *Engine) queueJoinedAntigravityCheck(p core.HostPrincipal, l *core.Agent, challenge string) {
	hw := &e.hostWakes
	hw.mu.Lock()
	defer hw.mu.Unlock()
	b := hw.bridges[p.HostID]
	if b == nil || !b.antigravity {
		return
	}
	now := time.Now()
	for key, old := range b.antigravityChecks {
		if !now.Before(old.until) {
			delete(b.antigravityChecks, key)
			continue
		}
		if old.request.Agent == l.ID {
			if old.matches(l, p) {
				return
			}
			delete(b.antigravityChecks, key)
		}
	}
	if len(b.antigravityChecks) >= wakeRequestBuffer {
		return
	}
	req := WakeRequest{
		ID: hw.nextRequestIDLocked(), Host: p.HostID, Agent: l.ID, Harness: wakeHarness(l),
		Thread: l.CurrentSession, CWD: cwdOf(l), NoNavigation: true, Attestation: challenge,
	}
	select {
	case b.ch <- req:
		if b.antigravityChecks == nil {
			b.antigravityChecks = make(map[string]joinedAntigravityCheck)
		}
		b.antigravityChecks[challenge] = joinedAntigravityCheck{
			principal: p, request: req, created: l.CreatedSerial, activation: l.Activation,
			until: now.Add(joinedAntigravityCheckTTL),
		}
	default:
	}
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
	proof, ok := b.antigravityChecks[result.Attestation]
	if !ok || proof.principal != p || proof.request.ID != result.ID {
		return joinedAntigravityCheck{}, false
	}
	delete(b.antigravityChecks, result.Attestation)
	return proof, time.Now().Before(proof.until)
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
