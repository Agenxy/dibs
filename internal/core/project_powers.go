// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"maps"
	"slices"
	"strings"
)

const (
	projectAdvisory        = "advisory"
	projectManagerAssigns  = "manager_assigns"
	projectFree            = "free"
	projectManagerApproves = "manager_approves"
)

// ProjectRules records the non-default parts of a specific charter version.
type ProjectRules struct {
	ManagerAssigns  bool
	ManagerApproves bool
}

func parseProjectRules(charter map[string]string) ProjectRules {
	return ProjectRules{
		ManagerAssigns:  charter["assignment"] == projectManagerAssigns,
		ManagerApproves: charter["leave"] == projectManagerApproves,
	}
}

// UsesProjectManagerRules reports new replay semantics, before writing an op.
func (op *Op) UsesProjectManagerRules() bool {
	switch op.Kind {
	case OpProjectCreate, OpProjectPublish:
		return parseProjectRules(op.ProjectCharter) != (ProjectRules{})
	case OpSendMessage:
		return op.ProjectAssignment != "" || op.ProjectID != ""
	case OpProjectLeaveRequest:
		return true
	case OpProjectLeave:
		return op.To != ""
	case OpForceRelease, OpAdoptAgent:
		return op.ProjectID != ""
	default:
		return false
	}
}

// HasProjectManagerData covers older state accepted from a compacted snapshot.
func (s *State) HasProjectManagerData() bool {
	for _, p := range s.Projects {
		if len(p.Rules) != 0 {
			return true
		}
		for _, member := range p.Members {
			if member.PendingLeave != 0 {
				return true
			}
		}
	}
	for _, m := range s.Messages {
		if m.ProjectLeave != "" || m.ProjectAssignment != "" {
			return true
		}
	}
	return false
}

func (p *Project) setRules(charter map[string]string) {
	rules := parseProjectRules(charter)
	if rules == (ProjectRules{}) {
		return
	}
	if p.Rules == nil {
		p.Rules = make(map[uint64]ProjectRules)
	}
	p.Rules[p.Version] = rules
}

func (p *Project) charterView(version uint64) Result {
	rules := p.Rules[version]
	assignment, leave := projectAdvisory, projectFree
	if rules.ManagerAssigns {
		assignment = projectManagerAssigns
	}
	if rules.ManagerApproves {
		leave = projectManagerApproves
	}
	return Result{"outside_mail": p.Charters[version], "assignment": assignment, "leave": leave}
}

// AdmitProjectPower checks the actor and, when named, each current member.
// Broadcast uses the same gate at selection and again on every writer leg.
func (s *State) AdmitProjectPower(id string, actor *Agent, human bool, members ...string) error {
	if actor == nil || actor.Gone() {
		return ErrBadToken
	}
	p := s.Projects[id]
	if p == nil || !human && !actor.IsCoordinator() && !p.manager(actor) {
		return errf("E_PROJECT_SCOPE", "use list_projects and a project_id you manage, or ask a board coordinator",
			"no manager authority for project %q", id)
	}
	for _, target := range members {
		if !p.member(s.Agents[target]) {
			return errf("E_PROJECT_SCOPE", "name a current member from list_projects",
				"%q is outside the current membership of %s", target, id)
		}
	}
	return nil
}

func (s *State) admitScopedProjectOp(op *Op) error {
	if op.ProjectID == "" {
		return nil
	}
	actor := s.AgentByToken(op.Token)
	switch op.Kind {
	case OpSendMessage:
		if op.Broadcast {
			return s.AdmitProjectPower(op.ProjectID, actor, op.ProjectActorHuman, op.To)
		}
	case OpForceRelease:
		return s.AdmitProjectPower(op.ProjectID, actor, op.ProjectActorHuman, op.To)
	case OpAdoptAgent:
		into := op.Space
		if into == "" && actor != nil {
			into = actor.ID
		}
		if err := s.AdmitProjectPower(op.ProjectID, actor, op.ProjectActorHuman, op.To, into); err != nil {
			return err
		}
		if s.Agents[op.To].Status != StatusDormant {
			return errf("E_PROJECT_SCOPE", "choose a dormant project member, or ask the board coordinator to review",
				"%q is not a dormant project member", op.To)
		}
	}
	return nil
}

// ProjectMember reports membership of the current incarnation for this ID.
func (s *State) ProjectMember(project, agent string) bool {
	p := s.Projects[project]
	return p != nil && p.member(s.Agents[agent])
}

// ProjectAssignment chooses the explicitly scoped project first. Ordinary send
// uses the lowest matching ID, so multiple memberships give one stable reason.
func (s *State) ProjectAssignment(op *Op) string {
	if op.MsgType != MsgRequest || op.ProjectMailHuman || op.Grant != "" || op.Adopt != "" ||
		op.Recovery != nil || op.Merge != nil {
		return ""
	}
	from, to := s.AgentByToken(op.Token), s.Agents[op.To]
	if from == nil || to == nil || from.ID == to.ID {
		return ""
	}
	if op.ProjectID != "" {
		p := s.Projects[op.ProjectID]
		if p.assigns(from, to) {
			return p.ID
		}
		return ""
	}
	for _, id := range slices.Sorted(maps.Keys(s.Projects)) {
		if s.Projects[id].assigns(from, to) {
			return id
		}
	}
	return ""
}

func (p *Project) assigns(from, to *Agent) bool {
	return p != nil && p.manager(from) && p.member(to) && p.Rules[p.Members[to.ID].AcceptedVersion].ManagerAssigns
}

// AssignedTo binds this mail to the member who consented to the assignment.
// A mailbox transfer can move the envelope, but cannot transfer that consent.
func (m *Message) AssignedTo(actor *Agent) bool {
	return m.ProjectAssignment != "" && actor != nil &&
		m.To == actor.ID && m.ProjectAssignmentTo == actor.ID && m.Serial >= actor.CreatedSerial
}

func (s *State) admitProjectResponse(op *Op) error {
	m := s.Messages[op.MsgSerial]
	actor := s.AgentByToken(op.Token)
	if m == nil || actor == nil || m.To != actor.ID {
		return nil
	}
	if m.AssignedTo(actor) && rejectsAssignment(m, op.Disposition) && strings.TrimSpace(op.Body) == "" {
		return errf("E_ASSIGNMENT_REASON", "call respond again with a nonempty body explaining why",
			"turning down assigned work requires a reason")
	}
	return s.admitProjectLeaveResponse(actor, m, op)
}

func rejectsAssignment(m *Message, disposition string) bool {
	return disposition == "decline" && (!m.Terminal() || m.State == MsgStateQueued) ||
		disposition == "deny" && !m.Terminal()
}
