// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/hostauth"
)

func TestJoinedAntigravityBindingRequiresOwnHostAndCurrentTarget(t *testing.T) {
	f := newCloudFixture(t)
	const conversation = "01a10520-0000-7000-8000-000000000117"
	const path = engine.JoinedAntigravityBindingPath
	workspace := t.TempDir()
	addHost := func(host string) map[string]string {
		t.Helper()
		admin := map[string]string{"X-Dibs-Local": "board-secret", "X-Dibs-Admin": "operator-proof"}
		status, data := f.post(f.private, "/api/admin/host-credentials", admin,
			map[string]string{"action": "add", "host_id": host, "label": host})
		credential, _ := data["credential"].(string)
		if status != http.StatusOK || credential == "" {
			t.Fatalf("host enrollment: HTTP %d %v", status, data)
		}
		return map[string]string{hostauth.Header: credential}
	}
	first, second := addHost("joined-a"), addHost("joined-b")
	for _, host := range []string{"joined-a", "joined-b"} {
		_, release, err := f.eng.AttachHostBridgeCapabilities(host, nil, nil, 0, false, false, true, true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
	}
	res, err := f.eng.Do(t.Context(), &core.Op{
		Kind: core.OpRegister, Name: "joined-seat",
		SessionAlias: conversation, V7Semantics: true,
		Agent: &core.AgentInfo{HostID: "joined-a", CWD: workspace, Harness: "antigravity"},
	})
	if err != nil {
		t.Fatal(err)
	}
	worker := res["token"].(string)
	list := func(headers map[string]string) []engine.JoinedAntigravityTarget {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.private.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		for name, value := range headers {
			req.Header.Set(name, value)
		}
		resp, err := f.private.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var targets []engine.JoinedAntigravityTarget
		if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&targets) != nil {
			t.Fatalf("binding target list: HTTP %d", resp.StatusCode)
		}
		return targets
	}
	targets := list(first)
	if len(targets) != 1 || targets[0].Session != conversation || targets[0].Workspace != workspace || len(list(second)) != 0 {
		t.Fatal("the authenticated host did not see just its own exact target")
	}
	target := targets[0]
	if status, _ := f.post(f.private, path, second, target); status != http.StatusForbidden {
		t.Fatalf("a foreign host could confirm the binding: HTTP %d", status)
	}
	if status, _ := f.post(f.private, path, map[string]string{"X-Dibs-Local": "board-secret"}, target); status != http.StatusForbidden {
		t.Fatalf("the unscoped board secret could confirm the binding: HTTP %d", status)
	}
	if _, err = f.eng.Do(t.Context(), &core.Op{Kind: core.OpUpdate, Token: worker, Agent: &core.AgentInfo{CWD: t.TempDir()}}); err != nil {
		t.Fatal(err)
	}
	if status, data := f.post(f.private, path, first, target); status != http.StatusOK || data["changed"] != false {
		t.Fatalf("stale workspace could confirm the binding: HTTP %d", status)
	}
	targets = list(first)
	if len(targets) != 1 || targets[0].Workspace == workspace {
		t.Fatal("the changed workspace was not offered for verification")
	}
	if status, data := f.post(f.private, path, first, targets[0]); status != http.StatusOK || data["changed"] != true {
		t.Fatalf("the enrolled host could not confirm the current binding: HTTP %d", status)
	}
	if status, data := f.post(f.private, path, first, targets[0]); status != http.StatusOK || data["changed"] != false {
		t.Fatalf("binding replay was not a no-op: HTTP %d", status)
	}
	if len(list(first)) != 0 {
		t.Fatal("bound target was offered again")
	}
}
