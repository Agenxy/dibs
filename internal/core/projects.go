// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Project operations and the snapshot feature that carries their state.
const (
	OpProjectCreate               = "project_create"
	OpProjectJoin                 = "project_join"
	OpProjectLeave                = "project_leave"
	OpProjectPublish              = "project_publish"
	OpProjectDecline              = "project_decline"
	OpProjectNotified             = "project_notified"
	FeatureProjectCharters        = "project-charters/v1"
	FeatureProjectManagers        = "project-managers/v1"
	FeatureProjectPublicDirectory = "project-public-directory/v1"
)

const (
	projectOpen       = "open"
	projectViaManager = "via_manager"
)

// Project is a chartered group. Agent.Project remains the checkout label.
type Project struct {
	PublicMembers map[string]uint64        `json:"public_members,omitempty"`
	ID            string                   `json:"id"`
	Name          string                   `json:"name"`
	Repo          *RepoIdentity            `json:"repo,omitempty"`
	Managers      map[string]uint64        `json:"managers"` // agent ID to creation serial
	Members       map[string]ProjectMember `json:"members"`
	Declines      map[ProjectDecline]bool  `json:"-"` // gob snapshot only; internal directory evidence
	Version       uint64                   `json:"version"`
	Charters      map[uint64]string        `json:"charters"` // version to outside_mail
	Rules         map[uint64]ProjectRules  `json:"rules,omitempty"`
}

// ProjectMember records consent and the highest version for which mail was queued.
type ProjectMember struct {
	CreatedSerial   uint64 `json:"created_serial"`
	AcceptedVersion uint64 `json:"accepted_version"`
	NotifiedVersion uint64 `json:"notified_version"`
	PendingLeave    uint64 `json:"pending_leave,omitempty"`
}

// ProjectDecline identifies one agent's directory on one machine.
type ProjectDecline struct {
	CreatedSerial uint64
	HostID        string
	Directory     string
}

func projectDeclineAt(a *Agent) ProjectDecline {
	if a.Agent == nil || a.Agent.CWD == "" {
		return ProjectDecline{CreatedSerial: a.CreatedSerial}
	}
	return ProjectDecline{CreatedSerial: a.CreatedSerial, HostID: a.Agent.HostID, Directory: CleanPath(a.Agent.CWD)}
}

func (p *Project) manager(a *Agent) bool {
	if a == nil {
		return false
	}
	c, present := p.Managers[a.ID]
	return present && c == a.CreatedSerial
}

func (p *Project) member(a *Agent) bool {
	if a == nil {
		return false
	}
	m, present := p.Members[a.ID]
	return present && m.CreatedSerial == a.CreatedSerial
}

// ProjectLead returns a current manager when membership identifies one
// unambiguous lead for the worker.
func (s *State) ProjectLead(worker *Agent) string {
	var lead string
	for _, project := range s.Projects {
		if !project.member(worker) {
			continue
		}
		for id := range project.Managers {
			manager := s.Agents[id]
			if id == worker.ID || manager.Gone() || !project.manager(manager) {
				continue
			}
			if lead != "" && lead != id {
				return ""
			}
			lead = id
		}
	}
	return lead
}

func (s *State) admitProject(op *Op) error {
	if err := s.admitScopedProjectOp(op); err != nil {
		return err
	}
	switch op.Kind {
	case OpRespond:
		return s.admitProjectResponse(op)
	case OpProjectLeaveRequest:
		return s.admitProjectLeaveRequest(op)
	case OpSendMessage:
		return s.admitProjectMail(op)
	case OpProjectNotified:
		return s.admitProjectNotice(op)
	case OpProjectCreate, OpProjectJoin, OpProjectLeave, OpProjectPublish, OpProjectDecline:
	default:
		return nil
	}
	a := s.AgentByToken(op.Token)
	if a == nil || a.Gone() {
		return ErrBadToken
	}
	if op.Kind == OpProjectCreate {
		return s.admitProjectCreate(op)
	}
	p := s.Projects[op.ProjectID]
	if p == nil {
		return errf("E_NO_PROJECT", "call list_projects for an existing project_id", "unknown project %q", op.ProjectID)
	}
	if op.Kind == OpProjectLeave {
		return s.admitDirectProjectLeave(p, a, op)
	}
	if err := p.admit(a, op); err != nil {
		return err
	}
	return s.admitProjectPublicMembers(p, op)
}

func admitProjectCharter(charter map[string]string) error {
	for _, key := range slices.Sorted(maps.Keys(charter)) {
		value := charter[key]
		switch {
		case key == "outside_mail" && (value == projectOpen || value == projectViaManager),
			key == "assignment" && (value == projectAdvisory || value == projectManagerAssigns),
			key == "leave" && (value == projectFree || value == projectManagerApproves):
			continue
		default:
			return errf("E_BAD_CHARTER",
				"use outside_mail open|via_manager, assignment advisory|manager_assigns, or leave free|manager_approves",
				"unsupported charter entry %q = %q", key, value)
		}
	}
	return nil
}

func (s *State) admitProjectCreate(op *Op) error {
	if strings.TrimSpace(op.Name) == "" || len(op.Name) > s.Limits.MaxNameBytes {
		return errf("E_BAD_ARG", "give create_project a short, nonempty name", "invalid project name")
	}
	if len(op.ProjectManagers) == 0 || len(op.ProjectManagers) > s.Limits.MaxAgents {
		return errf("E_BAD_ARG", "name at least one current manager by agent ID", "invalid manager count")
	}
	seen := map[string]bool{}
	for _, id := range op.ProjectManagers {
		if seen[id] || !s.Answerable(id) {
			return errf("E_BAD_ARG", "use distinct current agent IDs from check_in for managers", "invalid manager %q", id)
		}
		seen[id] = true
	}
	return admitProjectCharter(op.ProjectCharter)
}

func (p *Project) admit(a *Agent, op *Op) error {
	switch op.Kind {
	case OpProjectJoin:
		if op.ProjectVersion != p.Version {
			return errf("E_CHARTER_VERSION", "call list_projects, review the current charter, and join with its version",
				"%s now requires charter version %d", p.ID, p.Version)
		}
	case OpProjectPublish:
		if !p.manager(a) {
			return errf("E_FORBIDDEN", "ask a manager listed by list_projects to publish", "only a project manager may publish")
		}
		if p.Version == ^uint64(0) || op.ProjectVersion != p.Version+1 {
			return errf("E_CHARTER_VERSION", "call list_projects and publish the next charter_version",
				"publication must advance the current charter version %d by one", p.Version)
		}
		return admitProjectCharter(op.ProjectCharter)
	case OpProjectDecline:
		if projectDeclineAt(a).Directory == "" {
			return errf("E_BAD_ARG", "register with your working directory before declining a suggestion",
				"the agent has no working directory")
		}
	}
	return nil
}

func (s *State) admitProjectMail(op *Op) error {
	if len(s.Projects) == 0 {
		return nil
	}
	sender, to := s.AgentByToken(op.Token), s.Agents[op.To]
	if sender == nil || to == nil || !s.Answerable(op.To) || op.ProjectMailHuman ||
		sender.IsAdmin() || to.IsAdmin() || sender.Nonce == DibsNonce || to.Nonce == DibsNonce {
		return nil
	}
	// A retry of a recorded send only reads a receipt or gets a digest conflict.
	if op.OpID != "" && s.Dedup[dedupKey(sender.ID, op.OpID)] != nil {
		return nil
	}
	for _, id := range slices.Sorted(maps.Keys(s.Projects)) {
		p := s.Projects[id]
		if p.restrictsMail(sender, to) {
			return errf("E_PROJECT_MAIL", p.mailHint(s),
				"your accepted charter for %s routes outside mail via a manager", p.Name)
		}
	}
	return nil
}

func (p *Project) restrictsMail(sender, to *Agent) bool {
	return p.member(sender) && p.Charters[p.Members[sender.ID].AcceptedVersion] == projectViaManager &&
		!p.manager(sender) && !p.member(to) && !p.manager(to)
}

func (p *Project) mailHint(s *State) string {
	names := []string{}
	for id := range p.Managers {
		a := s.Agents[id]
		if s.Answerable(id) && p.manager(a) {
			names = append(names, fmt.Sprintf("%q", a.Name))
		}
	}
	if len(names) == 0 {
		return "send to the human for help routing this message or call leave_project to leave"
	}
	slices.Sort(names)
	return "send through a project manager at " + strings.Join(names, " or ")
}

func (s *State) applyProject(a *Agent, op *Op, now time.Time) (Result, []Event) {
	if op.Kind == OpProjectCreate {
		return s.createProject(a, op)
	}
	p := s.Projects[op.ProjectID]
	result := Result{"ok": true, "project_id": p.ID, "charter_version": p.Version}
	var evs []Event
	switch op.Kind {
	case OpProjectJoin:
		m := p.Members[a.ID]
		if !p.member(a) {
			m = ProjectMember{CreatedSerial: a.CreatedSerial, NotifiedVersion: op.ProjectVersion}
		}
		if m.AcceptedVersion == op.ProjectVersion {
			return result, nil
		}
		evs = s.cancelProjectLeave(evs, a, m.PendingLeave, 0, now)
		m.PendingLeave = 0
		m.AcceptedVersion = op.ProjectVersion
		p.Members[a.ID] = m
	case OpProjectLeave:
		target := a
		if op.To != "" {
			target = s.Agents[op.To]
		}
		if !p.member(target) {
			return result, nil
		}
		evs = s.cancelProjectLeave(evs, a, p.Members[target.ID].PendingLeave, 0, now)
		delete(p.Members, target.ID)
		delete(p.PublicMembers, target.ID)
		p.retainAcceptedCharters()
		result["left"] = true
		return result, append(evs, projectLeft(a.ID, target.ID, p.ID))
	case OpProjectPublish:
		p.Version = op.ProjectVersion
		p.Charters[p.Version] = cmp.Or(op.ProjectCharter["outside_mail"], projectOpen)
		p.setRules(op.ProjectCharter)
		p.setPublicMembers(op.PublicMembers)
		result["charter_version"] = p.Version
	case OpProjectDecline:
		key := projectDeclineAt(a)
		if p.Declines[key] {
			return result, nil
		}
		if p.Declines == nil {
			p.Declines = make(map[ProjectDecline]bool)
		}
		p.Declines[key] = true
	}
	p.retainAcceptedCharters()
	return result, append(evs, Event{Type: op.Kind, Agent: a.ID, Data: map[string]any{"project_id": p.ID}})
}

func (s *State) createProject(a *Agent, op *Op) (Result, []Event) {
	id := "project-" + strconv.FormatUint(s.Serial+1, 10)
	p := &Project{
		ID: id, Name: op.Name, Repo: repoIdentityOf(a), Version: 1,
		Managers: make(map[string]uint64, len(op.ProjectManagers)), Members: make(map[string]ProjectMember),
		Charters: map[uint64]string{1: cmp.Or(op.ProjectCharter["outside_mail"], projectOpen)},
	}
	p.setRules(op.ProjectCharter)
	for _, id := range op.ProjectManagers {
		p.Managers[id] = s.Agents[id].CreatedSerial
	}
	if s.Projects == nil {
		s.Projects = make(map[string]*Project)
	}
	s.Projects[id] = p
	return Result{"ok": true, "project_id": id, "charter_version": p.Version},
		[]Event{{Type: op.Kind, Agent: a.ID, Data: map[string]any{"project_id": id}}}
}

func (p *Project) retainAcceptedCharters() {
	referenced := map[uint64]bool{p.Version: true}
	for _, member := range p.Members {
		referenced[member.AcceptedVersion] = true
	}
	for v := range p.Charters {
		if !referenced[v] {
			delete(p.Charters, v)
			delete(p.Rules, v)
		}
	}
}

// ProjectDirectory lists current charter and live membership evidence.
func (s *State) ProjectDirectory() []Result {
	rows := []Result{}
	for _, id := range slices.Sorted(maps.Keys(s.Projects)) {
		p := s.Projects[id]
		row := p.summary()
		members := []Result{}
		for _, id := range slices.Sorted(maps.Keys(p.Members)) {
			a := s.Agents[id]
			if s.Answerable(id) && p.member(a) {
				member := p.Members[id]
				members = append(members, Result{
					"agent_id": id, "accepted_version": member.AcceptedVersion,
					"charter": p.charterView(member.AcceptedVersion),
				})
			}
		}
		row["members"] = members
		rows = append(rows, row)
	}
	return rows
}

func (p *Project) summary() Result {
	return Result{
		"project_id": p.ID, "name": p.Name, "managers": slices.Sorted(maps.Keys(p.Managers)),
		"charter_version": p.Version, "charter": p.charterView(p.Version),
		"public_members": slices.Sorted(maps.Keys(p.PublicMembers)),
	}
}

// SuggestedProjects lists chartered projects matching the registered checkout.
func (s *State) SuggestedProjects(a *Agent) []Result {
	var rows []Result
	repo := repoIdentityOf(a)
	if repo == nil {
		return rows
	}
	for _, id := range slices.Sorted(maps.Keys(s.Projects)) {
		p := s.Projects[id]
		if !p.member(a) && !p.Declines[projectDeclineAt(a)] && sameRepoIdentity(repo, p.Repo) {
			rows = append(rows, p.summary())
		}
	}
	return rows
}

// Project repository evidence and delivery preferences follow the canonical host
// just as a held claim's repository evidence does.
func (s *State) renameProjectHost(was, now string) bool {
	changed := false
	for _, p := range s.Projects {
		if p.Repo != nil && p.Repo.HostID == was {
			p.Repo.HostID = now
			changed = true
		}
		for k := range p.Declines {
			if k.HostID == was {
				delete(p.Declines, k)
				k.HostID = now
				p.Declines[k] = true
				changed = true
			}
		}
	}
	return changed
}
