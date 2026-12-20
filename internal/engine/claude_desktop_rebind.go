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

// rebindJoinedClaude returns the reason when it preserves the existing binding.
func (e *Engine) rebindJoinedClaude(target *core.Agent, obs ClaudeHostObservation, host string) string {
	current := threadIDOf(target)
	changing := current != obs.Process.Session
	if changing && !slices.Contains(obs.Lineage, current) {
		return "The joined host returned incomplete lineage for the current CLI session."
	}
	for _, row := range e.state.Agents {
		if row == target || row.Retired() || e.remoteHostOf(row) != host {
			continue
		}
		if row.HoldsSession(obs.Process.Session) {
			return "Another seat matches the app lineage or holds the destination CLI session."
		}
		if changing && e.joinedClaudeCandidate(row) {
			known, observed := e.joinedClaudeEvidence(row)
			if slices.Contains(obs.Lineage, threadIDOf(row)) || (observed && known.App == obs.App) {
				return "Another seat matches the app lineage or holds the destination CLI session."
			}
		}
	}
	if changing && !e.saveClaudeBinding(target, obs.Process) {
		return "The hub could not record the confirmed binding."
	}
	return ""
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
