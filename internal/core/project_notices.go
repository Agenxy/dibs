// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"fmt"
	"maps"
	"slices"
	"time"
)

func (s *State) admitProjectNotice(op *Op) error {
	actor := s.AgentByToken(op.Token)
	if actor == nil || actor.Nonce != DibsNonce {
		return errf("E_FORBIDDEN", "use list_projects to read the charter", "only dibs issues charter notices")
	}
	p, to := s.Projects[op.ProjectID], s.Agents[op.To]
	if p == nil || !s.Answerable(op.To) || !p.member(to) ||
		p.Members[op.To].NotifiedVersion+1 != op.ProjectVersion || op.ProjectVersion > p.Version {
		return errf("E_BAD_ARG", "notify only a member with a version still waiting", "charter notice is no longer pending")
	}
	if !op.MailboxCapacity || op.MsgType != MsgNotify || op.Body == "" || len(op.Body) > s.Limits.MaxBodyBytes {
		return errf("E_BAD_ARG", "record a bounded notification for the pending charter", "invalid charter notice")
	}
	return nil
}

func (s *State) applyProjectNotice(actor *Agent, op *Op, now time.Time) (Result, []Event, error) {
	res, evs, err := s.applySend(actor, op, now)
	if err != nil {
		return res, evs, err
	}
	p := s.Projects[op.ProjectID]
	member := p.Members[op.To]
	member.NotifiedVersion = op.ProjectVersion
	p.Members[op.To] = member
	return res, evs, nil
}

// PendingProjectNotices builds one candidate per member of the selected project
// or of all projects when id is empty. The persisted cursor only moves in Apply.
func (s *State) PendingProjectNotices(id string) []*Op {
	if id != "" {
		return s.pendingNotices(s.Projects[id])
	}
	var pending []*Op
	for _, id := range slices.Sorted(maps.Keys(s.Projects)) {
		pending = append(pending, s.pendingNotices(s.Projects[id])...)
	}
	return pending
}

func (s *State) pendingNotices(p *Project) []*Op {
	var pending []*Op
	for _, id := range slices.Sorted(maps.Keys(p.Members)) {
		m := p.Members[id]
		if m.NotifiedVersion >= p.Version || !s.Answerable(id) || !p.member(s.Agents[id]) {
			continue
		}
		version := m.NotifiedVersion + 1
		pending = append(pending, &Op{
			Kind: OpProjectNotified, ProjectID: p.ID, ProjectVersion: version,
			To: id, MsgType: MsgNotify, MailboxCapacity: true, MailboxUnreadOnly: true,
			Body: fmt.Sprintf("Project %s published charter version %d. Call list_projects to review the current charter. "+
				"Your accepted rules only change when you call join_project with the current charter_version.", p.ID, version),
		})
	}
	return pending
}
