// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"errors"
	"strings"
	"testing"
)

func charterState(t *testing.T) (*State, string) {
	t.Helper()
	s := NewState("node", DefaultLimits())
	for _, name := range []string{"manager", "member", "outsider", "admin", "dibs"} {
		r := &Op{Kind: OpRegister, Name: name, NewToken: name, Nonce: "project-test:" + name, AgentKind: KindPersistent}
		if name == "dibs" {
			r.Nonce = DibsNonce
		}
		if name == "manager" || name == "member" {
			r.Agent = &AgentInfo{HostID: "old-host", CWD: "/tools/work", RepoDir: "/tools/.git"}
		}
		mustApply(t, s, r, t0)
	}
	mustApply(t, s, &Op{Kind: OpGrantRole, To: "admin", Mode: RoleAdmin}, t0)
	p := enterProject(t, s, &Op{Kind: OpProjectCreate, Name: "tools", Token: "manager", ProjectManagers: []string{"manager"}})
	return s, p["project_id"].(string)
}

func enterProject(t *testing.T, s *State, op *Op) Result {
	t.Helper()
	if err := s.Admit(op); err != nil {
		t.Fatalf("%s: %v", op.Kind, err)
	}
	return mustApply(t, s, op, t0)
}

func charterError(t *testing.T, s *State, op *Op, code string) string {
	t.Helper()
	err := s.Admit(op)
	var domain *Error
	if !errors.As(err, &domain) || domain.Code != code || domain.Hint == "" {
		t.Fatalf("%s got %v, want %s with a hint", op.Kind, err, code)
	}
	return domain.Hint
}

func TestProjectsAdmitOnlyCurrentExplicitConsent(t *testing.T) {
	s, id := charterState(t)
	enterProject(t, s, &Op{Kind: OpProjectJoin, Token: "member", ProjectID: id, ProjectVersion: 1})
	publish := &Op{
		Kind: OpProjectPublish, Token: "member", ProjectID: id, ProjectVersion: 2,
		ProjectCharter: map[string]string{"outside_mail": "via_manager"},
	}
	charterError(t, s, publish, "E_FORBIDDEN")
	publish.Token = "manager"
	publish.ProjectVersion = 3
	charterError(t, s, publish, "E_CHARTER_VERSION")
	publish.ProjectVersion = 2
	publish.ProjectCharter["leave"] = "manager_suggests"
	charterError(t, s, publish, "E_BAD_CHARTER")
	delete(publish.ProjectCharter, "leave")
	enterProject(t, s, publish)
	memberSend := &Op{Kind: OpSendMessage, Token: "member", To: "outsider", MsgType: MsgNotify, Body: "status"}
	if err := s.Admit(memberSend); err != nil {
		t.Fatalf("unaccepted v2 blocked open v1: %v", err)
	}
	charterError(t, s, &Op{Kind: OpProjectJoin, Token: "outsider", ProjectID: id, ProjectVersion: 1}, "E_CHARTER_VERSION")
	join := &Op{Kind: OpProjectJoin, Token: "member", ProjectID: id, ProjectVersion: 2}
	enterProject(t, s, join)
	serial := s.Serial
	enterProject(t, s, join)
	if s.Serial != serial {
		t.Fatal("identical consent wrote another ledger op")
	}
	if hint := charterError(t, s, memberSend, "E_PROJECT_MAIL"); !strings.Contains(hint, "manager") {
		t.Fatalf("missing manager address: %s", hint)
	}
	for _, to := range []string{"manager", "admin", "dibs"} {
		send := *memberSend
		send.To = to
		if err := s.Admit(&send); err != nil {
			t.Fatalf("exempt recipient %s was blocked: %v", to, err)
		}
	}
	memberSend.ProjectMailHuman = true
	if err := s.Admit(memberSend); err != nil {
		t.Fatalf("human mail was blocked: %v", err)
	}
	memberSend.ProjectMailHuman = false
	enterProject(t, s, &Op{Kind: OpProjectLeave, Token: "member", ProjectID: id})
	if err := s.Admit(memberSend); err != nil {
		t.Fatalf("leaving did not release the rule: %v", err)
	}
}

func TestProjectNoticesWaitForMailboxSpace(t *testing.T) {
	s, id := charterState(t)
	s.Limits.MaxMailboxDepth = 1
	enterProject(t, s, &Op{Kind: OpProjectJoin, Token: "member", ProjectID: id, ProjectVersion: 1})
	ask := enterProject(t, s, &Op{Kind: OpSendMessage, Token: "outsider", To: "member", MsgType: MsgQuestion, Body: "awaiting reply"})
	enterProject(t, s, &Op{Kind: OpProjectPublish, Token: "manager", ProjectID: id, ProjectVersion: 2})
	pending := s.PendingProjectNotices("")
	if len(pending) != 1 || pending[0].To != "member" || pending[0].ProjectVersion != 2 {
		t.Fatalf("expected one pending notice: %+v", pending)
	}
	notice := pending[0]
	notice.Token = "manager"
	charterError(t, s, notice, "E_FORBIDDEN")
	notice.Token = "dibs"
	if err := s.Admit(notice); !errors.Is(err, ErrMailboxFull) {
		t.Fatalf("notice got %v with no mailbox space", err)
	}
	if s.Projects[id].Members["member"].NotifiedVersion != 1 {
		t.Fatal("a refusal advanced the notice watermark")
	}
	enterProject(t, s, &Op{
		Kind: OpRespond, Token: "member", MsgSerial: ask["msg_serial"].(uint64),
		Disposition: "answer", Body: "answered",
	})
	enterProject(t, s, notice)
	if len(s.PendingProjectNotices(id)) != 0 {
		t.Fatal("notice was still pending after its send")
	}
	charterError(t, s, notice, "E_BAD_ARG")
}

func TestProjectDeclineSurvivesHostAdoption(t *testing.T) {
	s, id := charterState(t)
	member := s.AgentByToken("member")
	if len(s.SuggestedProjects(member)) != 1 {
		t.Fatal("fixture did not suggest the project")
	}
	enterProject(t, s, &Op{Kind: OpProjectDecline, Token: "member", ProjectID: id})
	serial := s.Serial
	enterProject(t, s, &Op{Kind: OpProjectDecline, Token: "member", ProjectID: id})
	if s.Serial != serial {
		t.Fatal("declining the same directory wrote another record")
	}
	mustApply(t, s, &Op{Kind: OpHostRenamed, HostWas: "old-host", HostNow: "new-host"}, t0)
	if s.Projects[id].Repo.HostID != "new-host" || len(s.SuggestedProjects(member)) != 0 {
		t.Fatal("host adoption dropped repository or decline evidence")
	}
	if n := len(s.ProjectDirectory()); n != 1 {
		t.Fatalf("project directory has %d projects", n)
	}
}

func TestProjectManagerRulesScopeAndRecordedAssignment(t *testing.T) {
	s, id := charterState(t)
	enterProject(t, s, &Op{
		Kind: OpProjectPublish, Token: "manager", ProjectID: id, ProjectVersion: 2,
		ProjectCharter: map[string]string{"assignment": projectManagerAssigns},
	})
	enterProject(t, s, &Op{Kind: OpProjectJoin, Token: "member", ProjectID: id, ProjectVersion: 2})
	force := &Op{Kind: OpForceRelease, Token: "manager", ProjectID: id, To: "outsider"}
	charterError(t, s, force, "E_PROJECT_SCOPE")
	force.To = "member"
	if err := s.Admit(force); err != nil {
		t.Fatalf("member scope refused: %v", err)
	}
	broadcast := &Op{Kind: OpSendMessage, Token: "manager", ProjectID: id, To: "outsider", Broadcast: true}
	charterError(t, s, broadcast, "E_PROJECT_SCOPE")
	adopt := &Op{Kind: OpAdoptAgent, Token: "manager", ProjectID: id, To: "member", Space: "outsider"}
	charterError(t, s, adopt, "E_PROJECT_SCOPE")

	request := &Op{Kind: OpSendMessage, Token: "manager", To: "member", MsgType: MsgRequest, Body: "new work"}
	request.ProjectAssignment = s.ProjectAssignment(request)
	if request.ProjectAssignment != id || !request.UsesProjectManagerRules() {
		t.Fatalf("missing assignment: %s", request.ProjectAssignment)
	}
	serial := enterProject(t, s, request)["msg_serial"].(uint64)
	if m := s.Messages[serial]; !m.AssignedTo(s.Agents["member"]) || m.AssignedTo(s.Agents["outsider"]) {
		t.Fatal("assignment is not bound to the member's mailbox")
	}
	enterProject(t, s, &Op{Kind: OpProjectPublish, Token: "manager", ProjectID: id, ProjectVersion: 3})
	enterProject(t, s, &Op{Kind: OpProjectJoin, Token: "member", ProjectID: id, ProjectVersion: 3})
	if s.ProjectAssignment(request) != "" {
		t.Fatal("new requests must follow the currently accepted advisory policy")
	}
	decline := &Op{Kind: OpRespond, Token: "member", MsgSerial: serial, Disposition: "decline"}
	charterError(t, s, decline, "E_ASSIGNMENT_REASON")
	decline.Body = "Other work in progress."
	enterProject(t, s, decline)
	if !s.HasProjectManagerData() || s.Messages[serial].State != MsgStateDeclined {
		t.Fatal("historical assignment must still require the reader feature")
	}
}

func TestProjectLeaveApprovesOnlyTheCurrentMembership(t *testing.T) {
	s, id := charterState(t)
	enterProject(t, s, &Op{
		Kind: OpProjectPublish, Token: "manager", ProjectID: id, ProjectVersion: 2,
		ProjectCharter: map[string]string{"leave": projectManagerApproves},
	})
	join := &Op{Kind: OpProjectJoin, Token: "member", ProjectID: id, ProjectVersion: 2}
	enterProject(t, s, join)
	member := s.Agents["member"]
	op := &Op{Kind: OpProjectLeave, Token: "member", ProjectID: id}
	charterError(t, s, op, "E_PROJECT_LEAVE")
	s.PrepareProjectMembership(member, op, t0)
	if op.Kind != OpProjectLeaveRequest || op.To != "manager" {
		t.Fatalf("expected a typed leave request: %+v", op)
	}
	ask := enterProject(t, s, op)["msg_serial"].(uint64)
	retry := &Op{Kind: OpProjectLeave, Token: "member", ProjectID: id}
	if got := s.PrepareProjectMembership(member, retry, t0); got["msg_serial"] != ask {
		t.Fatalf("leave retry lost the pending request: %v", got)
	}
	decision := &Op{Kind: OpRespond, Token: "manager", MsgSerial: ask, Disposition: "queue"}
	charterError(t, s, decision, "E_BAD_DISPOSITION")
	rogueRemoval := &Op{Kind: OpProjectLeave, Token: "manager", ProjectID: id, To: "member"}
	charterError(t, s, rogueRemoval, "E_FORBIDDEN")
	adminRemoval := &Op{Kind: OpProjectLeave, Token: "admin", ProjectID: id, To: "member"}
	s.PrepareProjectMembership(s.Agents["admin"], adminRemoval, t0)
	enterProject(t, s, adminRemoval)
	enterProject(t, s, join)
	decision.Disposition = "approve"
	if _, _, err := s.Apply(decision, t0); err == nil || !s.ProjectMember(id, "member") {
		t.Fatalf("an old leave decision affected a new membership: %v", err)
	}
}

func TestProjectLeaveReroutesWhenManagerBecomesDormant(t *testing.T) {
	s, _ := charterState(t)
	created := enterProject(t, s, &Op{
		Kind: OpProjectCreate, Name: "other", Token: "manager",
		ProjectManagers: []string{"manager", "outsider"}, ProjectCharter: map[string]string{"leave": projectManagerApproves},
	})
	id := created["project_id"].(string)
	enterProject(t, s, &Op{Kind: OpProjectJoin, Token: "member", ProjectID: id, ProjectVersion: 1})
	leave := func() *Op {
		op := &Op{Kind: OpProjectLeave, Token: "member", ProjectID: id}
		s.PrepareProjectMembership(s.Agents["member"], op, t0)
		return op
	}
	first := leave()
	if first.To != "manager" {
		t.Fatalf("wrong initial manager: %s", first.To)
	}
	previous := enterProject(t, s, first)["msg_serial"].(uint64)
	enterProject(t, s, &Op{Kind: OpSweep, DeadAgents: []string{"manager"}})
	second := leave()
	if second.To != "outsider" {
		t.Fatalf("did not route to the other manager: %s", second.To)
	}
	replacement := enterProject(t, s, second)["msg_serial"].(uint64)
	if prior := s.Messages[previous]; prior.State != MsgStateWithdrawn || prior.SupersededBy != replacement {
		t.Fatalf("first leave request remains open: %+v", prior)
	}
	enterProject(t, s, &Op{Kind: OpSweep, DeadAgents: []string{"outsider"}})
	direct := leave()
	if direct.Kind != OpProjectLeave || direct.To != "" {
		t.Fatalf("no active manager should permit an immediate exit: %+v", direct)
	}
	enterProject(t, s, direct)
	if s.ProjectMember(id, "member") || s.Messages[replacement].State != MsgStateWithdrawn {
		t.Fatal("the exit did not clear the membership and pending decision")
	}
}
