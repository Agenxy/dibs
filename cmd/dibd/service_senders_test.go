// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

func TestServiceSenderHTTPSBothListenersAndNoAuthorityFallback(t *testing.T) {
	f := newCloudFixture(t)
	join := httptest.NewTLSServer(joinedOnlyHandler(f.eng, "board-secret"))
	t.Cleanup(join.Close)
	if _, err := f.eng.Do(t.Context(), &core.Op{Kind: core.OpRegister, Name: "recipient"}); err != nil {
		t.Fatal(err)
	}
	admin := map[string]string{"X-Dibs-Local": "board-secret", "X-Dibs-Admin": "operator-proof"}
	status, minted := f.post(f.private, "/api/admin/service-senders", admin,
		map[string]any{"action": "add", "name": "job", "recipients": []string{"recipient"}})
	credential, _ := minted["credential"].(string)
	if status != http.StatusOK || !strings.HasPrefix(credential, "dibs_service_v1_") {
		t.Fatalf("admin service mint failed: HTTP %d code %v", status, minted["code"])
	}
	status, _ = f.post(f.public, "/mcp", map[string]string{"X-Dibs-Service-Credential": credential, "Authorization": "Bearer " + f.key},
		map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"})
	if status != http.StatusForbidden {
		t.Fatalf("service credential fell through to invitation authority: HTTP %d", status)
	}
	for _, srv := range []*httptest.Server{f.private, join} {
		for _, version := range []string{"2026-07-28", "2025-11-25"} {
			headers := map[string]string{"X-Dibs-Service-Credential": credential, "MCP-Protocol-Version": version}
			call := func(method string, params map[string]any) map[string]any {
				t.Helper()
				status, out := f.post(srv, "/mcp", headers, map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
				if status != http.StatusOK {
					t.Fatalf("%s HTTP %d: %v", method, status, out)
				}
				return out
			}
			catalog := call("tools/list", map[string]any{})
			result, _ := catalog["result"].(map[string]any)
			tools, _ := result["tools"].([]any)
			if len(tools) != 1 || tools[0].(map[string]any)["name"] != "send" {
				t.Fatalf("service exposed broad catalog: %v", catalog)
			}
			for _, method := range []string{"resources/list", "resources/read", "subscriptions/listen", "tasks/get"} {
				if call(method, map[string]any{"uri": "dibs://board"})["error"] == nil {
					t.Fatalf("service could call %s", method)
				}
			}
			for _, args := range []map[string]any{
				{"to": "recipient", "type": "request", "body": "deny"},
				{"to": "recipient", "type": "notify", "body": "deny", "token": "any"},
				{"to": "recipient", "type": "notify", "body": "deny", "grant": "admin"},
				{"to": "human", "type": "notify", "body": "deny"},
			} {
				out := call("tools/call", map[string]any{"name": "send", "arguments": args})
				encoded, _ := json.Marshal(out)
				if !strings.Contains(string(encoded), "E_SERVICE_") {
					t.Fatalf("scope refusal missing: %s", encoded)
				}
			}
			out := call("tools/call", map[string]any{"name": "send", "arguments": map[string]any{"to": "recipient", "type": "notify", "body": "allowed"}})
			result, _ = out["result"].(map[string]any)
			if result == nil || result["isError"] == true {
				t.Fatalf("allowed service notify failed: %v", out)
			}
		}
		for _, path := range []string{"/api/admin/service-senders", "/api/hosts", "/mcp"} {
			headers := map[string]string{"X-Dibs-Service-Credential": credential, "X-Dibs-Local": "board-secret", "X-Dibs-Admin": "operator-proof"}
			status, _ := f.post(srv, path, headers, map[string]any{})
			if status != http.StatusForbidden {
				t.Fatalf("mixed service credentials fell through at %s: HTTP %d", path, status)
			}
		}
	}
	status, _ = f.post(f.private, "/api/admin/service-senders", admin, map[string]any{"action": "revoke", "service": "job"})
	if status != http.StatusOK {
		t.Fatalf("revoke HTTP %d", status)
	}
	for _, srv := range []*httptest.Server{f.private, join} {
		status, _ := f.post(srv, "/mcp", map[string]string{"X-Dibs-Service-Credential": credential}, map[string]any{})
		if status != http.StatusUnauthorized {
			t.Fatalf("revoked service HTTP %d", status)
		}
	}
}
