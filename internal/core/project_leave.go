// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"fmt"
	"maps"
	"slices"
	"time"
)

// OpProjectLeaveRequest creates ordinary mail and records the membership's
// current decision request in the same fold. A legacy leave op still leaves.
const OpProjectLeaveRequest = "project_leave_request"

// PrepareProjectMembership runs after authentication and before append. The
// pending serial bounds mail history capture when the fold cancels an ask.
func (s *State) PrepareProjectMembership(actor *Agent, op *Op, now time.Time) Result {
	p := s.Projects[op.ProjectID]
	target := actor
	if op.To != "" {
		target = s.Agents[op.To]
	}
	if p == nil || !p.member(target) {
		return nil
	}
	member := p.Members[target.ID]
	op.MsgSerial = member.PendingLeave
	if op.Kind != OpProjectLeave || op.To != "" || !p.Rules[member.AcceptedVersion].ManagerApproves {
		return nil
	}
	pending := s.Messages[member.PendingLeave]
	if p.validPendingLeave(s, pending, actor.ID, now) {
		op.Kind, op.To, op.MsgType = OpProjectLeaveRequest, pending.To, MsgRequest
		return Result{
			"ok": true, "project_id": p.ID, "state": pending.State,
			"msg_serial": pending.Serial, "manager": pending.To,
		}
	}
	for _, id := range slices.Sorted(maps.Keys(p.Managers)) {
		if !p.activeManager(s, id, actor.ID) {
			continue
		}
		op.Kind, op.To, op.MsgType = OpProjectLeaveRequest, id, MsgRequest
		op.Body = fmt.Sprintf("Request to leave project %s (%s). "+
			"Approve to end this membership or deny to keep it.", p.Name, p.ID)
		return nil
	}
	return nil // Without a reachable decision-maker, leave immediately.
}

func (p *Project) validPendingLeave(s *State, m *Message, member string, now time.Time) bool {
	return m != nil && !m.Terminal() && (m.Deadline.IsZero() || now.Before(m.Deadline)) &&
		m.From == member && m.To == m.ProjectLeaveManager && p.activeManager(s, m.To, member)
}

func (p *Project) activeManager(s *State, id, member string) bool {
	manager := s.Agents[id]
	return id != member && p.manager(manager) && manager.Status == StatusActive
}

func (s *State) admitDirectProjectLeave(p *Project, actor *Agent, op *Op) error {
	if op.To != "" {
		if !actor.IsAdmin() && !op.ProjectActorHuman {
			return errf("E_FORBIDDEN", "omit agent to leave yourself, or ask the person or an admin to remove a member",
				"only the person and admins may remove a member")
		}
		return nil
	}
	if !p.member(actor) || !p.Rules[p.Members[actor.ID].AcceptedVersion].ManagerApproves {
		return nil
	}
	for id := range p.Managers {
		if p.activeManager(s, id, actor.ID) {
			return errf("E_PROJECT_LEAVE", "call leave_project to ask an active manager for a decision",
				"the accepted charter requires manager approval")
		}
	}
	return nil
}

func (s *State) admitProjectLeaveRequest(op *Op) error {
	p, from := s.Projects[op.ProjectID], s.AgentByToken(op.Token)
	if from == nil {
		return ErrBadToken
	}
	if p == nil || !p.member(from) || !p.Rules[p.Members[from.ID].AcceptedVersion].ManagerApproves ||
		!p.activeManager(s, op.To, from.ID) {
		return errf("E_PROJECT_LEAVE", "call leave_project with the project_id to recalculate the leave route",
			"no active manager decision route for this membership")
	}
	return nil
}

func (s *State) applyProjectLeaveRequest(actor *Agent, op *Op, now time.Time) (Result, []Event, error) {
	result, evs, err := s.applySend(actor, op, now)
	if err != nil {
		return nil, nil, err
	}
	p := s.Projects[op.ProjectID]
	member := p.Members[actor.ID]
	replacement := result["msg_serial"].(uint64)
	evs = s.cancelProjectLeave(evs, actor, member.PendingLeave, replacement, now)
	member.PendingLeave = replacement
	p.Members[actor.ID] = member
	result["project_id"], result["state"], result["manager"] = p.ID, MsgStatePending, op.To
	return result, evs, nil
}

func (s *State) cancelProjectLeave(evs []Event, actor *Agent, old, replacement uint64, now time.Time) []Event {
	if m := s.Messages[old]; m != nil && !m.Terminal() {
		evs = append(evs, s.withdrawRecord(actor, m, &Op{
			Body: "The project leave request no longer applies.", SupersededBy: replacement,
		}, now))
	}
	return evs
}

func (s *State) admitProjectLeaveResponse(actor *Agent, m *Message, op *Op) error {
	if m.ProjectLeave == "" || m.Terminal() || op.Disposition == "withdraw" {
		return nil
	}
	if (op.Disposition != "approve" && op.Disposition != "deny") || len(op.Milestones) != 0 {
		return errf("E_BAD_DISPOSITION", messageDispositionHint(m), "project leave requests take a decision")
	}
	p, member := s.Projects[m.ProjectLeave], s.Agents[m.From]
	if p == nil || !p.member(member) || p.Members[m.From].PendingLeave != m.Serial ||
		m.ProjectLeaveManager != actor.ID || !p.manager(actor) {
		return errf("E_PROJECT_LEAVE", "ask the member to call leave_project again for its current membership",
			"the membership or its leave route changed")
	}
	return nil
}

func (s *State) finishProjectLeaveResponse(actor *Agent, m *Message, result Result, evs []Event) []Event {
	if m.ProjectLeave == "" {
		return evs
	}
	p := s.Projects[m.ProjectLeave]
	member := p.Members[m.From]
	result["project_id"] = p.ID
	if m.State == MsgStateApproved {
		delete(p.Members, m.From)
		delete(p.PublicMembers, m.From)
		p.retainAcceptedCharters()
		result["left"] = true
		return append(evs, projectLeft(actor.ID, m.From, p.ID))
	}
	member.PendingLeave = 0
	p.Members[m.From] = member
	result["left"] = false
	return evs
}

func projectLeft(actor, member, id string) Event {
	return Event{Type: OpProjectLeave, Agent: actor, To: member, Data: map[string]any{
		"project_id": id, "member": member,
	}}
}
