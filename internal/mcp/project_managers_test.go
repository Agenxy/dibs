// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

func (f projectFixture) publishManagerRules() {
	f.t.Helper()
	f.ok("publish_project_charter", map[string]any{
		"token": f.manager, "project_id": f.id, "charter_version": 2,
		"charter": map[string]any{"assignment": "manager_assigns", "leave": "manager_approves"},
	})
}

func (f projectFixture) leave(token string) map[string]any {
	f.t.Helper()
	return f.ok("leave_project", map[string]any{"token": token, "project_id": f.id})
}

func (f projectFixture) request(token string) any {
	f.t.Helper()
	return f.ok("send", map[string]any{
		"token": token, "to": "member", "type": "request", "body": "work request",
	})["msg_serial"]
}

func (f projectFixture) verdict(token string, serial any, disposition, body string) map[string]any {
	f.t.Helper()
	if serial == nil {
		f.t.Fatal("expected a message serial")
	}
	return toolCall(f.t, f.srv, "respond", map[string]any{
		"token": token, "msg_serial": serial, "disposition": disposition, "body": body,
	})
}

func (f projectFixture) members() []any {
	f.t.Helper()
	return f.ok("list_projects", map[string]any{"token": f.manager})["projects"].([]any)[0].(map[string]any)["members"].([]any)
}

func TestProjectManagerRulesBindAcceptedVersion(t *testing.T) {
	f := newProjectFixture(t, "open")
	wantProjectOK(t, f.join(f.member, 1))
	f.publishManagerRules()
	old := f.request(f.manager)
	wantProjectOK(t, f.verdict(f.member, old, "decline", ""))
	if got := f.leave(f.member); got["msg_serial"] != nil || len(f.members()) != 0 {
		t.Fatalf("v1 consent must permit free leave after v2 is published: %v", got)
	}
	wantProjectOK(t, f.join(f.member, 2))
	assigned := f.request(f.manager)
	ordinary := f.request(f.peer)
	leave := f.leave(f.member)["msg_serial"]
	result := f.verdict(f.member, assigned, "decline", "  ")
	hint, _ := result["hint"].(string)
	if result["code"] != "E_ASSIGNMENT_REASON" || !strings.Contains(hint, "body") {
		t.Fatalf("expected an actionable decline refusal: %v", result)
	}
	owed := f.ok("check_in", map[string]any{"token": f.member})["owed_work"].([]any)
	if len(owed) != 1 || owed[0].(map[string]any)["msg_serial"] != assigned {
		t.Fatalf("assigned request must arrive in owed_work: %v", owed)
	}
	wantProjectOK(t, f.verdict(f.member, assigned, "approve", ""))
	wantProjectOK(t, f.verdict(f.member, ordinary, "approve", ""))
	owed = f.ok("check_in", map[string]any{"token": f.member})["owed_work"].([]any)
	if len(owed) != 2 || owed[0].(map[string]any)["msg_serial"] != assigned {
		t.Fatalf("assigned work must precede newer ordinary work: %v", owed)
	}
	wantProjectOK(t, f.verdict(f.member, f.request(f.manager), "decline", "Already committed elsewhere."))
	if f.leave(f.member)["msg_serial"] != leave {
		t.Fatal("leave retry did not return the existing request")
	}
	wantProjectOK(t, f.verdict(f.manager, leave, "deny", "Please arrange a handoff."))
	if len(f.members()) != 1 {
		t.Fatal("denial changed membership")
	}
	wantProjectOK(t, f.verdict(f.manager, f.leave(f.member)["msg_serial"], "approve", ""))
	if len(f.members()) != 0 {
		t.Fatal("approval did not remove membership")
	}
}

func TestProjectManagerScopedBroadcast(t *testing.T) {
	f := newProjectFixture(t, "open")
	wantProjectOK(t, f.join(f.member, 1))
	got := f.ok("broadcast", map[string]any{
		"token": f.manager, "project_id": f.id, "type": "notify", "body": "Project-only notice.",
	})
	if got["delivered"] != float64(1) {
		t.Fatalf("expected delivery only to the member: %v", got)
	}
	inbox := f.ok("inbox", map[string]any{"token": f.member})["inbox"].([]any)
	if len(inbox) != 1 || inbox[0].(map[string]any)["from"] != "manager" {
		t.Fatalf("project mail lacks the manager's identity: %v", inbox)
	}
	if got := toolCall(t, f.srv, "broadcast", map[string]any{
		"token": f.peer, "project_id": f.id, "type": "notify", "body": "Outside scope.",
	}); got["code"] != "E_PROJECT_SCOPE" {
		t.Fatalf("non-manager broadcast was not refused by scoped admission: %v", got)
	}
}

func TestProjectManagerScopedForceRelease(t *testing.T) {
	f := newProjectFixture(t, "open")
	wantProjectOK(t, f.join(f.member, 1))
	memberPath, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outsidePath, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.ok("check_in", map[string]any{"token": f.member})
	f.ok("check_in", map[string]any{"token": f.peer})
	f.ok("claim", map[string]any{"token": f.member, "path": memberPath, "mode": "exclusive"})
	f.ok("claim", map[string]any{"token": f.peer, "path": outsidePath, "mode": "exclusive"})
	result := f.ok("force_release", map[string]any{
		"token": f.manager, "project_id": f.id, "path": memberPath, "agent": "member",
	})
	if result["was_held_by"] != "member" {
		t.Fatalf("wrong claim released: %v", result)
	}
	got := toolCall(t, f.srv, "force_release", map[string]any{
		"token": f.manager, "project_id": f.id, "path": outsidePath, "agent": "outside",
	})
	if got["code"] != "E_PROJECT_SCOPE" {
		t.Fatalf("expected refusal for an outside claim: %v", got)
	}
}

func TestProjectManagerLeaveWithoutLiveManager(t *testing.T) {
	srv, eng, _ := newServerWithEngine(t)
	f := projectFixture{t: t, srv: srv}
	f.manager, f.member = f.register("manager"), f.register("member")
	f.id = f.ok("create_project", map[string]any{
		"token": f.manager, "name": "tools", "managers": []string{"manager"},
	})["project_id"].(string)
	f.publishManagerRules()
	wantProjectOK(t, f.join(f.member, 2))
	pending := f.leave(f.member)["msg_serial"]
	if pending == nil {
		t.Fatal("the live manager should receive the leave request")
	}
	if _, err := eng.Do(t.Context(), &core.Op{Kind: core.OpSweep, DeadAgents: []string{"manager"}}); err != nil {
		t.Fatal(err)
	}
	if got := f.leave(f.member); got["msg_serial"] != nil || len(f.members()) != 0 {
		t.Fatalf("unavailable manager blocked leave: %v", got)
	}
}

func TestProjectManagerScopedAdoption(t *testing.T) {
	srv, eng, _ := newServerWithEngine(t)
	f := projectFixture{t: t, srv: srv}
	f.manager, f.member, f.peer = f.register("manager"), f.register("member"), f.register("outside")
	heir := f.ok("register", map[string]any{
		"name": "heir", "kind": "persistent", "session_id": "independent-session",
	})["token"].(string)
	f.id = f.ok("create_project", map[string]any{
		"token": f.manager, "name": "tools", "managers": []string{"manager"},
	})["project_id"].(string)
	wantProjectOK(t, f.join(f.member, 1))
	wantProjectOK(t, f.join(heir, 1))
	wantProjectOK(t, f.send(f.peer, "member", "mail retained on a dormant member"))
	if _, err := eng.Do(t.Context(), &core.Op{Kind: core.OpSweep, DeadAgents: []string{"member"}}); err != nil {
		t.Fatal(err)
	}
	wantProjectOK(t, f.join(f.manager, 1))
	args := map[string]any{"token": f.manager, "project_id": f.id, "agent": "member", "into": "outside"}
	if got := toolCall(t, f.srv, "adopt_agent", args); got["code"] != "E_PROJECT_SCOPE" {
		t.Fatalf("adoption could reach a non-member recipient: %v", got)
	}
	args["into"] = "manager"
	if got := toolCall(t, f.srv, "adopt_agent", args); got["code"] != "E_NOT_PERMITTED" {
		t.Fatalf("mailbox custody let a manager move mail into its own inbox: %v", got)
	}
	args["into"] = "heir"
	result := f.ok("adopt_agent", args)
	if result["messages"] != float64(1) || result["into"] != "heir" {
		t.Fatalf("mail did not move to the in-project heir: %v", result)
	}
}

func TestProjectAssignmentsFollowThePersonsRequests(t *testing.T) {
	srv, eng, _ := newServerWithEngine(t)
	f := projectFixture{t: t, srv: srv}
	f.manager, f.member, f.peer = f.register("manager"), f.register("member"), f.register("outside")
	f.id = f.ok("create_project", map[string]any{
		"token": f.manager, "name": "tools", "managers": []string{"manager"},
	})["project_id"].(string)
	f.publishManagerRules()
	wantProjectOK(t, f.join(f.member, 2))
	_, person, err := eng.HumanAgent(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	fromPerson := f.request(person)
	assigned := f.request(f.manager)
	ordinary := f.request(f.peer)
	wantProjectOK(t, f.verdict(f.member, ordinary, "approve", ""))
	row := f.ok("check_in", map[string]any{"token": f.member})
	owed, _ := row["owed_work"].([]any)
	for i, serial := range []any{fromPerson, assigned, ordinary} {
		if len(owed) != 3 || owed[i].(map[string]any)["msg_serial"] != serial {
			t.Fatalf("expected person, assignment, then ordinary accepted work: %v", owed)
		}
	}
	wantProjectOK(t, f.verdict(f.member, fromPerson, "approve", ""))
	response := f.verdict(f.member, f.request(f.peer), "queue", "")
	wantProjectOK(t, response)
	next, _ := response["owed_work"].([]any)
	if len(next) != 1 || next[0].(map[string]any)["msg_serial"] != fromPerson {
		t.Fatalf("compact respond ignored the person's priority: %v", next)
	}
	f.ok("declare", map[string]any{"token": f.member, "text": "Work remains advisory."})
	f.ok("claim", map[string]any{"token": f.member, "path": t.TempDir(), "mode": "exclusive"})
}

func TestProjectLeaveOverridesAndStaleDecision(t *testing.T) {
	srv, eng, _ := newServerWithEngine(t)
	f := projectFixture{t: t, srv: srv}
	f.manager, f.member = f.register("manager"), f.register("member")
	f.id = f.ok("create_project", map[string]any{
		"token": f.manager, "name": "tools", "managers": []string{"manager"},
	})["project_id"].(string)
	f.publishManagerRules()
	_, person, err := eng.HumanAgent(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	admin := f.register("admin")
	if _, err := eng.GrantRole(t.Context(), "admin", core.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	for _, override := range []string{person, admin} {
		wantProjectOK(t, f.join(f.member, 2))
		ask := f.leave(f.member)["msg_serial"]
		args := map[string]any{"token": f.manager, "agent": "member", "project_id": f.id}
		if got := toolCall(t, f.srv, "leave_project", args); got["code"] != "E_FORBIDDEN" {
			t.Fatalf("manager bypassed the member's leave decision: %v", got)
		}
		args["token"] = override
		if got := f.ok("leave_project", args); got["left"] != true || len(f.members()) != 0 {
			t.Fatalf("authorized removal failed: %v", got)
		}
		wantProjectOK(t, f.join(f.member, 2))
		if got := f.verdict(f.manager, ask, "approve", ""); got["code"] != "E_MSG_FINAL" || len(f.members()) != 1 {
			t.Fatalf("an old approval changed the new membership: %v", got)
		}
	}
}

func TestProjectManagerHasNoPowerInAnotherProject(t *testing.T) {
	srv, eng, _ := newServerWithEngine(t)
	f := projectFixture{t: t, srv: srv}
	f.manager, f.member, f.peer = f.register("manager"), f.register("member"), f.register("outside")
	f.id = f.ok("create_project", map[string]any{
		"token": f.manager, "name": "tools", "managers": []string{"manager"},
	})["project_id"].(string)
	wantProjectOK(t, f.join(f.member, 1))
	other := f.ok("create_project", map[string]any{
		"token": f.peer, "name": "other", "managers": []string{"outside"},
	})["project_id"].(string)
	f.ok("join_project", map[string]any{"token": f.member, "project_id": other, "charter_version": 1})
	args := map[string]any{"token": f.manager, "project_id": other, "type": "notify", "body": "Project update."}
	if got := toolCall(t, f.srv, "broadcast", args); got["code"] != "E_PROJECT_SCOPE" {
		t.Fatalf("board granted manager powers in another project: %v", got)
	}
	if _, err := eng.GrantRole(t.Context(), "manager", core.RoleCoordinator); err != nil {
		t.Fatal(err)
	}
	if got := f.ok("broadcast", args); got["delivered"] != float64(1) {
		t.Fatalf("board coordinator lost scope across projects: %v", got)
	}
}

func TestProjectAssignedDenialRequiresReason(t *testing.T) {
	f := newProjectFixture(t, "open")
	f.publishManagerRules()
	wantProjectOK(t, f.join(f.member, 2))
	assigned := f.request(f.manager)
	if got := f.verdict(f.member, assigned, "deny", ""); got["code"] != "E_ASSIGNMENT_REASON" {
		t.Fatalf("denying an assignment needs the same reason as declining it: %v", got)
	}
	wantProjectOK(t, f.verdict(f.member, assigned, "deny", "Already committed elsewhere."))
}
