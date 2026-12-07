// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"log/slog"
	"slices"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

func (e *Engine) observeClaudeStart(session, host, event string) harnessenv.ClaudeDesktopSession {
	if event != "SessionStart" || (host != "" && host != e.HostID() && host != e.NodeID()) {
		return harnessenv.ClaudeDesktopSession{}
	}
	return harnessenv.ObserveClaudeDesktop("", session)
}

// claudeDesktopTarget matches the current binding against local app lineage.
// A third party holding the new CLI id or multiple rows claiming the same app
// makes the handover ambiguous. No mailbox follows a guess.
func (e *Engine) claudeDesktopTarget(obs harnessenv.ClaudeDesktopSession) *core.Agent {
	var target *core.Agent
	for _, a := range e.state.Agents {
		if a.Retired() || !e.ownsHost(a) {
			continue
		}
		matches := e.matchesClaudeDesktop(a, obs)
		if a.HoldsSession(obs.Process.Session) && (!matches || a.SessionIsCurrent(obs.Process.Session)) {
			return nil
		}
		if !matches {
			continue
		}
		if target != nil {
			return nil
		}
		target = a
	}
	return target
}

func (e *Engine) matchesClaudeDesktop(a *core.Agent, obs harnessenv.ClaudeDesktopSession) bool {
	anchor := claudeDesktopAnchor(a)
	if surfaceOf(a) != harnessenv.ClaudeDesktop || anchor == "" || a.GuessedSession(anchor) {
		return false
	}
	if slices.Contains(obs.KnownCLIs, anchor) {
		return true
	}
	alert := e.appBindings[a.ID]
	return alert.created == a.CreatedSerial && alert.thread == threadIDOf(a) && alert.appSession == obs.App
}

// An older bridge could make a process placeholder current after a real
// bind. The stated primary still identifies the app conversation in that row.
func claudeDesktopAnchor(a *core.Agent) string {
	if processSessionPlaceholder(a.CurrentSession) && looksLikeThreadID(a.SessionID) {
		return a.SessionID
	}
	return threadIDOf(a)
}

func (e *Engine) rebindClaudeDesktop(obs harnessenv.ClaudeDesktopSession, expected *core.Agent) {
	if obs.Process.PID == 0 {
		return
	}
	target := e.claudeDesktopTarget(obs)
	if target == nil || (expected != nil && target != expected) {
		return
	}
	op := &core.Op{
		Kind: core.OpRefreshSessionProcess, AgentID: target.ID, V7Semantics: true,
		SessionID: obs.Process.Session, PID: obs.Process.PID, ProcStart: obs.Process.Start,
	}
	if err := e.state.Admit(op); err != nil {
		return
	}
	if _, err := e.applyAndLedger(op, time.Now()); err != nil {
		slog.Error("could not rebind the running Claude Desktop session", "agent", target.ID, "err", err)
		return
	}
	delete(e.appBindings, target.ID)
}
