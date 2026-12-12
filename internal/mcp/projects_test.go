// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

type projectFixture struct {
	t       *testing.T
	srv     *httptest.Server
	manager string
	member  string
	peer    string
	id      string
}

func newProjectFixture(t *testing.T, policy string) projectFixture {
	t.Helper()
	srv, _ := newServer(t)
	f := projectFixture{t: t, srv: srv}
	f.manager = f.register("manager")
	f.member = f.register("member")
	f.peer = f.register("outside")
	p := f.ok("create_project", map[string]any{
		"token": f.manager, "name": "tools", "managers": []string{"manager"},
		"charter": map[string]any{"outside_mail": policy},
	})
	f.id, _ = p["project_id"].(string)
	if f.id == "" || p["charter_version"] != float64(1) {
		t.Fatalf("create did not return an address and v1: %v", p)
	}
	return f
}

func (f projectFixture) register(name string) string {
	f.t.Helper()
	r := f.ok("register", map[string]any{"name": name, "kind": "persistent"})
	token, _ := r["token"].(string)
	if token == "" {
		f.t.Fatalf("register %s returned no token", name)
	}
	return token
}

func (f projectFixture) ok(tool string, args map[string]any) map[string]any {
	f.t.Helper()
	r := toolCall(f.t, f.srv, tool, args)
	if r["__is_error"] == true {
		f.t.Fatalf("%s refused: %v", tool, r)
	}
	return r
}

func (f projectFixture) join(token string, v int) map[string]any {
	return toolCall(f.t, f.srv, "join_project", map[string]any{
		"token": token, "project_id": f.id, "charter_version": v,
	})
}

func (f projectFixture) publish(token, policy string, v int) map[string]any {
	return toolCall(f.t, f.srv, "publish_project_charter", map[string]any{
		"token": token, "project_id": f.id, "charter_version": v,
		"charter": map[string]any{"outside_mail": policy},
	})
}

func (f projectFixture) send(token, to, body string) map[string]any {
	return toolCall(f.t, f.srv, "send", map[string]any{"token": token, "to": to, "type": "notify", "body": body})
}

func wantProjectOK(t *testing.T, r map[string]any) {
	t.Helper()
	if r["__is_error"] == true || r["ok"] != true {
		t.Fatalf("expected success: %v", r)
	}
}

func TestProjectCharterChangesBindOnlyAfterConsent(t *testing.T) {
	f := newProjectFixture(t, "open")
	wantProjectOK(t, f.join(f.member, 1))
	wantProjectOK(t, f.publish(f.manager, "via_manager", 2))
	wantProjectOK(t, f.send(f.member, "outside", "still open under v1"))
	if stale := f.join(f.peer, 1); stale["code"] != "E_CHARTER_VERSION" {
		t.Fatalf("newcomer joined with stale version: %v", stale)
	}
	wantProjectOK(t, f.join(f.member, 2))
	refusal := f.send(f.member, "outside", "blocked under v2")
	hint, _ := refusal["hint"].(string)
	if refusal["code"] != "E_PROJECT_MAIL" || !strings.Contains(hint, "manager") {
		t.Fatalf("expected a manager-addressed refusal: %v", refusal)
	}
	wantProjectOK(t, f.publish(f.manager, "open", 3))
	if got := f.send(f.member, "outside", "still blocked under v2"); got["code"] != "E_PROJECT_MAIL" {
		t.Fatalf("new permissive charter erased earlier consent: %v", got)
	}
	wantProjectOK(t, f.join(f.member, 3))
	wantProjectOK(t, f.send(f.member, "outside", "open after accepting v3"))
}

func TestProjectCharterRestrictsSendAndLeaveRestoresIt(t *testing.T) {
	f := newProjectFixture(t, "via_manager")
	wantProjectOK(t, f.join(f.member, 1))
	wantProjectOK(t, f.send(f.member, "manager", "forward for me"))
	wantProjectOK(t, f.send(f.manager, "outside", "manager forwarding"))
	wantProjectOK(t, f.send(f.member, "human", "person can always receive mail"))
	wantProjectOK(t, f.send(f.peer, "member", "incoming remains open"))
	f.ok("check_in", map[string]any{"token": f.member})
	f.ok("declare", map[string]any{"token": f.member, "text": "work without a charter permission"})
	f.ok("claim", map[string]any{"token": f.member, "path": t.TempDir(), "mode": "exclusive"})
	if got := f.publish(f.member, "open", 2); got["code"] != "E_FORBIDDEN" {
		t.Fatalf("member published a charter: %v", got)
	}
	f.ok("leave_project", map[string]any{"token": f.member, "project_id": f.id})
	wantProjectOK(t, f.send(f.member, "outside", "sent after leaving"))
	if rows := f.ok("list_projects", map[string]any{"token": f.member})["projects"]; rows == nil {
		t.Fatal("list_projects returned no directory")
	}
}

func TestProjectCharterPublicationNotifiesEachMemberOnce(t *testing.T) {
	f := newProjectFixture(t, "open")
	second := f.register("second-member")
	for _, member := range []string{f.member, second} {
		wantProjectOK(t, f.join(member, 1))
	}
	wantProjectOK(t, f.publish(f.manager, "via_manager", 2))
	if got := f.publish(f.manager, "via_manager", 2); got["code"] != "E_CHARTER_VERSION" {
		t.Fatalf("repeat publication did not require a new version: %v", got)
	}
	// Another publication also drains pending notices. Without a persisted
	// version watermark it would send version 2 again instead of version 3.
	wantProjectOK(t, f.publish(f.manager, "open", 3))
	for _, member := range []string{f.member, second} {
		r := f.ok("inbox", map[string]any{"token": member})
		messages, _ := r["inbox"].([]any)
		counts := map[string]int{}
		for _, entry := range messages {
			m, _ := entry.(map[string]any)
			body, _ := m["body"].(string)
			if !strings.Contains(body, f.id) || m["from"] != "dibs" {
				continue
			}
			for _, version := range []string{"version 2", "version 3"} {
				if strings.Contains(body, version) {
					counts[version]++
				}
			}
		}
		if counts["version 2"] != 1 || counts["version 3"] != 1 {
			t.Fatalf("expected one notice per version and member: %v", messages)
		}
	}
}

func TestProjectSuggestionsUsePortableRepositoryAndRememberDeclines(t *testing.T) {
	srv, _ := newServer(t)
	f := projectFixture{t: t, srv: srv}
	const repo = "github.com/example/tooling"
	manager := f.registerCheckout("manager", "ma", "alpha-host", "/work/tools", "/shared/common", repo)
	p := f.ok("create_project", map[string]any{
		"token": manager["token"], "name": "tooling", "managers": []string{"manager"},
	})
	f.id = p["project_id"].(string)
	unrelated := f.registerCheckout("unrelated", "un", "beta-host", "/work/tools", "/shared/common", "")
	if unrelated["suggested_projects"] != nil {
		t.Fatalf("suggested a project from a local path on another host: %v", unrelated["suggested_projects"])
	}
	joined := f.registerCheckout("candidate", "ca", "beta-host", "/different/clone", "/different/common", repo)
	projects, _ := joined["suggested_projects"].([]any)
	if len(projects) != 1 || projects[0].(map[string]any)["project_id"] != f.id {
		t.Fatalf("portable repository did not suggest the project: %v", projects)
	}
	list := f.ok("list_projects", map[string]any{"token": joined["token"]})
	row := list["projects"].([]any)[0].(map[string]any)
	if len(row["members"].([]any)) != 0 {
		t.Fatalf("register joined the project: %v", row)
	}
	f.ok("decline_project", map[string]any{"token": joined["token"], "project_id": f.id})
	same := f.registerCheckout("candidate", "ca", "beta-host", "/different/clone", "/different/common", repo)
	if same["suggested_projects"] != nil {
		t.Fatalf("same directory repeated its declined suggestion: %v", same["suggested_projects"])
	}
	other := f.registerCheckout("candidate", "ca", "beta-host", "/other/clone", "/different/common", repo)
	if other["suggested_projects"] == nil {
		t.Fatal("decline in the original directory suppressed a new directory")
	}
}

func (f projectFixture) registerCheckout(name, nonce, host, dir, common, remote string) map[string]any {
	f.t.Helper()
	r := rpc(f.t, f.srv, "2026-07-28", "tools/call", map[string]any{
		"name":      "register",
		"arguments": map[string]any{"name": name, "nonce": nonce, "kind": "persistent", "cwd": dir},
		"_meta": map[string]any{HostMetaKey: host, RepoMetaKey: map[string]any{
			"dir": common, "root": dir, "remote": remote,
		}},
	})
	result, ok := r["result"].(map[string]any)
	if !ok || result["isError"] == true {
		f.t.Fatalf("register %s was refused: %v", name, r)
	}
	content := result["content"].([]any)[0].(map[string]any)["text"].(string)
	var out map[string]any
	if err := json.Unmarshal([]byte(content), &out); err != nil || out["token"] == nil {
		f.t.Fatalf("register %s yielded no token: %v", name, out)
	}
	return out
}
