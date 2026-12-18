// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"slices"

	"github.com/agenxy/dibs/internal/core"
)

// Use current charter membership first. A checkout label names a project but
// cannot establish membership across machines or between unrelated repositories.
func (e *Engine) unreachableClaudeProjects(recipient *core.Agent) []string {
	var names []string
	hasCharter := false
	for _, project := range e.state.Projects {
		if !projectHasSeat(project, recipient) {
			continue
		}
		hasCharter = true
		if !e.projectHasReachableSeat(func(a *core.Agent) bool { return projectHasSeat(project, a) }) {
			names = append(names, project.Name)
		}
	}
	if !hasCharter && core.SameProject(recipient.Agent, recipient.Agent) && recipient.Agent.Project != "" &&
		!e.projectHasReachableSeat(func(a *core.Agent) bool { return core.SameProject(a.Agent, recipient.Agent) }) {
		names = append(names, recipient.Agent.Project)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func projectHasSeat(project *core.Project, a *core.Agent) bool {
	member, joined := project.Members[a.ID]
	manager, manages := project.Managers[a.ID]
	return joined && member.CreatedSerial == a.CreatedSerial || manages && manager == a.CreatedSerial
}

func (e *Engine) projectHasReachableSeat(member func(*core.Agent) bool) bool {
	for _, a := range e.state.Agents {
		if a.Retired() || e.isTheHuman(a.ID) || !member(a) {
			continue
		}
		seen, _ := e.seenEvidence(a, false)
		if e.contactLooksLiveAt(a, seen) || e.hasWakeRoute(a) || e.socketOwnsDelivery(a) ||
			(e.ownsHost(a) && a.PID > 1 && e.sameProcess(a)) {
			return true
		}
		if obs, ok := e.joinedClaudeEvidence(a); ok && obs.Process.PID > 1 {
			return true
		}
	}
	return false
}
