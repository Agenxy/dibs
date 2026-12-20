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
	if event != "SessionStart" || (host != "" && !e.localBoardHost(host)) {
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
	anchor := threadIDOf(a)
	if surfaceOf(a) != harnessenv.ClaudeDesktop || anchor == "" || a.GuessedSession(anchor) {
		return false
	}
	if slices.Contains(obs.KnownCLIs, anchor) {
		return true
	}
	alert := e.appBindings[a.ID]
	return alert.created == a.CreatedSerial && alert.thread == threadIDOf(a) && alert.appSession == obs.App
}

func (e *Engine) rebindClaudeDesktop(obs harnessenv.ClaudeDesktopSession, expected *core.Agent) {
	if obs.Process.PID == 0 {
		return
	}
	target := e.claudeDesktopTarget(obs)
	if target == nil || (expected != nil && target != expected) {
		return
	}
	e.saveClaudeBinding(target, obs.Process)
}

func (e *Engine) rebindJoinedClaude(target *core.Agent, obs ClaudeHostObservation, host string) bool {
	current := threadIDOf(target)
	changing := current != obs.Process.Session
	if changing && !slices.Contains(obs.Lineage, current) {
		return false // an older bridge or incomplete lineage cannot move a seat
	}
	for _, row := range e.state.Agents {
		if row == target || row.Retired() || e.remoteHostOf(row) != host {
			continue
		}
		if row.HoldsSession(obs.Process.Session) {
			return false
		}
		if changing && e.joinedClaudeCandidate(row) {
			known, observed := e.joinedClaudeEvidence(row)
			if slices.Contains(obs.Lineage, threadIDOf(row)) || (observed && known.App == obs.App) {
				return false
			}
		}
	}
	if !changing {
		return true
	}
	return e.saveClaudeBinding(target, obs.Process)
}

func (e *Engine) saveClaudeBinding(target *core.Agent, process harnessenv.SessionProcess) bool {
	op := &core.Op{
		Kind: core.OpRefreshSessionProcess, AgentID: target.ID, V7Semantics: true,
		SessionID: process.Session, PID: process.PID, ProcStart: process.Start,
	}
	if err := e.state.Admit(op); err != nil {
		return false
	}
	if _, err := e.applyAndLedger(op, time.Now()); err != nil {
		slog.Error("could not rebind the running Claude Desktop session", "agent", target.ID, "err", err)
		return false
	}
	delete(e.appBindings, target.ID)
	return true
}
