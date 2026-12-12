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
	publish.ProjectCharter["leave"] = "manager_approves"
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
