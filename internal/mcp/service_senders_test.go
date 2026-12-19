// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/ledger"
)

func serviceSenderFixture(t *testing.T) (*httptest.Server, *engine.Engine) {
	t.Helper()
	dir := t.TempDir()
	key, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	journal, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"), "service-test", key)
	if err != nil {
		t.Fatal(err)
	}
	eng := engine.New(core.NewState("service-test", core.DefaultLimits()), journal, nil)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { eng.Run(ctx); close(done) }()
	srv := httptest.NewServer(New(eng))
	t.Cleanup(func() { srv.Close(); stop(); <-done; _ = journal.Close() })
	return srv, eng
}

// This contract uses public wire calls and existing fixture types only, so it
// also compiles on unchanged main. Missing mint/authorization behavior is RED,
// not a missing new Go identifier or a hand-installed service policy.
func serviceSenderCall(t *testing.T, srv *httptest.Server, version string, args map[string]any) map[string]any {
	t.Helper()
	out := rpc(t, srv, version, "tools/call", map[string]any{"name": "service_senders", "arguments": args})
	if failure, ok := out["error"]; ok {
		return map[string]any{"rpc_error": failure}
	}
	result, ok := out["result"].(map[string]any)
	if !ok {
		t.Fatalf("invalid RPC envelope: %v", out)
	}
	content, ok := result["content"].([]any)
	if !ok || len(content) != 1 {
		t.Fatalf("invalid service result: %v", result)
	}
	text, _ := content[0].(map[string]any)["text"].(string)
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("service response is not JSON: %v", err)
	}
	return payload
}

func TestServiceSenderMintIsAdminOnly(t *testing.T) {
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		t.Run(version, func(t *testing.T) {
			srv, eng := serviceSenderFixture(t)
			token := registerOn(t, srv, version, "caller")
			registerOn(t, srv, version, "receiver")
			for _, role := range []string{core.RoleMember, core.RoleCoordinator} {
				if _, err := eng.GrantRole(t.Context(), "caller", role); err != nil {
					t.Fatal(err)
				}
				for _, action := range []string{"add", "list", "revoke"} {
					got := serviceSenderCall(t, srv, version, map[string]any{
						"token": token, "action": action, "name": "job", "service_id": "job",
						"recipients": []string{"receiver"},
					})
					hint, _ := got["hint"].(string)
					if got["code"] != "E_NOT_ADMIN" || hint == "" || !strings.Contains(strings.ToLower(hint), "admin") {
						t.Errorf("%s %s must refuse with admin guidance: %v", role, action, got)
					}
				}
			}
		})
	}
}

func TestServiceSenderMintListRevokeThroughMCP(t *testing.T) {
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		t.Run(version, func(t *testing.T) {
			srv, eng := serviceSenderFixture(t)
			token := registerOn(t, srv, version, "admin")
			registerOn(t, srv, version, "receiver")
			if _, err := eng.GrantRole(t.Context(), "admin", core.RoleAdmin); err != nil {
				t.Fatal(err)
			}
			added := serviceSenderCall(t, srv, version, map[string]any{
				"token": token, "action": "add", "name": "job", "recipients": []string{"receiver"},
			})
			secret, _ := added["credential"].(string)
			id, _ := added["service_id"].(string)
			if secret == "" || id == "" || added["lifetime"] != "until_revoked" || added["token"] != nil {
				t.Fatalf("admin mint must return one service-only credential and explicit lifetime; code=%v RPC=%v",
					added["code"], added["rpc_error"])
			}
			listed := serviceSenderCall(t, srv, version, map[string]any{"token": token, "action": "list"})
			encoded, err := json.Marshal(listed)
			if err != nil {
				t.Fatal(err)
			}
			if listed["services"] == nil || !mentions(listed, id) || strings.Contains(string(encoded), secret) ||
				strings.Contains(string(encoded), "verifier") {
				t.Fatal("service inventory must name the issuance without exposing its credential/verifier")
			}
			revoked := serviceSenderCall(t, srv, version, map[string]any{"token": token, "action": "revoke", "service_id": id})
			if revoked["revoked"] != true {
				t.Fatalf("revoke did not retire service authority: %v", revoked)
			}
		})
	}
}
