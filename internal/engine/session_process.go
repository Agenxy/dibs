// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

type sessionProcessKey struct{}

// WithSessionProcess carries locally verified session evidence to the writer.
// The authenticated operation still selects the actor.
func WithSessionProcess(ctx context.Context, process harnessenv.SessionProcess) context.Context {
	return context.WithValue(ctx, sessionProcessKey{}, process)
}

func sessionProcessFrom(ctx context.Context) harnessenv.SessionProcess {
	process, _ := ctx.Value(sessionProcessKey{}).(harnessenv.SessionProcess)
	return process
}

// The request already passed the token and rate gates. Recheck process and
// session ownership on the writer before folding either half of the repair.
func (e *Engine) verifiedProcessReplacement(l *core.Agent, process harnessenv.SessionProcess) (bool, string) {
	if process.PID <= 1 || process.Start <= 0 || l.Status != core.StatusActive ||
		!e.ownsHost(l) || e.isTheHuman(l.ID) {
		return false, ""
	}
	if process.ChatGPTBridge {
		return e.chatGPTProcessMatchesBinding(l, process) && e.processStillRunning(process), ""
	}
	if l.PID <= 1 || l.PID == process.PID || e.prober == nil || e.prober.Alive(l.PID) || !e.processStillRunning(process) {
		return false, ""
	}
	return e.mayClaimSession(process.Session, l.Token, "", e.HostID())
}

func (e *Engine) chatGPTProcessMatchesBinding(l *core.Agent, process harnessenv.SessionProcess) bool {
	session := l.CurrentSession
	if session == "" {
		session = l.SessionID
	}
	if surfaceOf(l) != harnessenv.ChatGPTApp || session != process.Session || l.GuessedSession(session) ||
		l.PID == process.PID && l.ProcStart == process.Start {
		return false
	}
	// Delayed calls from older bridges cannot replace a newer live process.
	return process.Start >= l.ProcStart || !e.sameProcess(l)
}

func (e *Engine) processStillRunning(process harnessenv.SessionProcess) bool {
	clock, ok := e.prober.(StartClock)
	if !ok {
		return false
	}
	start, live := clock.StartMillis(process.PID)
	return live && start == process.Start
}

func (e *Engine) refreshAuthenticatedProcess(l *core.Agent, process harnessenv.SessionProcess, now time.Time) error {
	ok, taken := e.verifiedProcessReplacement(l, process)
	if !ok {
		return nil
	}
	op := &core.Op{
		Kind: core.OpRefreshSessionProcess, Token: l.Token, V7Semantics: true,
		SessionID: process.Session, SessionTakenFrom: taken, PID: process.PID, ProcStart: process.Start,
	}
	if err := e.state.Admit(op); err != nil {
		return err
	}
	_, err := e.applyAndLedger(op, now)
	return err
}
