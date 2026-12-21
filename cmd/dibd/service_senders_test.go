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
	human := registerHumanAPI(http.NewServeMux(), f.eng, nil, t.TempDir())
	join := httptest.NewTLSServer(joinedOnlyHandler(f.eng, "board-secret", human))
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

// Both grants enter through real admin mint and verified HTTPS service send.
// A per-send flag must never be able to manufacture mint-time authority.
func TestServiceHumanPagingRequiresExplicitMintGrant(t *testing.T) {
	for _, granted := range []bool{false, true} {
		t.Run(map[bool]string{false: "default-denied", true: "explicitly-granted"}[granted], func(t *testing.T) {
			f := newCloudFixture(t)
			if _, err := f.eng.Do(t.Context(), &core.Op{Kind: core.OpRegister, Name: "recipient"}); err != nil {
				t.Fatal(err)
			}
			admin := map[string]string{"X-Dibs-Local": "board-secret", "X-Dibs-Admin": "operator-proof"}
			mint := map[string]any{"action": "add", "name": "job", "recipients": []string{"recipient"}}
			if granted {
				mint["may_alert_human"] = true
			}
			status, issued := f.post(f.private, "/api/admin/service-senders", admin, mint)
			key, _ := issued["credential"].(string)
			if status != http.StatusOK || key == "" {
				t.Fatalf("mint setup failed HTTP%d code=%v", status, issued["code"])
			}
			for _, version := range []string{"2026-07-28", "2025-11-25"} {
				for _, priority := range []string{"low", "normal", "high", "urgent"} {
					args := map[string]any{"to": "recipient", "type": "notify", "body": "alert", "priority": priority}
					out := servicePagingSend(t, f, key, version, args)
					wantDenied := !granted && (priority == "high" || priority == "urgent")
					if (out["code"] == "E_SERVICE_SCOPE") != wantDenied || (!wantDenied && out["msg_serial"] == nil) {
						t.Fatalf("grant=%v priority=%s code=%v hint=%v serial=%v", granted, priority, out["code"], out["hint"], out["msg_serial"])
					}
				}
				forged := servicePagingSend(t, f, key, version, map[string]any{
					"to": "recipient", "type": "notify", "body": "forged", "may_alert_human": true,
				})
				if forged["code"] != "E_SERVICE_SCOPE" {
					t.Fatal("send accepted caller-supplied paging authority")
				}
			}
			status, listed := f.post(f.private, "/api/admin/service-senders", admin, map[string]any{"action": "list"})
			rows, _ := listed["services"].([]any)
			if status != http.StatusOK || len(rows) != 1 || rows[0].(map[string]any)["may_alert_human"] != granted {
				t.Fatal("service board projection did not expose the explicit paging grant")
			}
			status, _ = f.post(f.private, "/api/admin/service-senders", admin, map[string]any{"action": "revoke", "service": "job"})
			if status != http.StatusOK {
				t.Fatal("revoke setup failed")
			}
			status, reminted := f.post(f.private, "/api/admin/service-senders", admin, map[string]any{
				"action": "remint", "service": "job", "recipients": []string{"recipient"},
			})
			newKey, _ := reminted["credential"].(string)
			if status != http.StatusOK || newKey == "" || newKey == key {
				t.Fatal("remint setup failed")
			}
			out := servicePagingSend(t, f, newKey, "2026-07-28", map[string]any{
				"to": "recipient", "type": "notify", "body": "reset", "priority": "urgent",
			})
			if out["code"] != "E_SERVICE_SCOPE" {
				t.Fatal("remint inherited paging permission without an explicit new grant")
			}
		})
	}
}

func servicePagingSend(t *testing.T, f *cloudFixture, key, version string, args map[string]any) map[string]any {
	t.Helper()
	status, out := f.post(f.private, "/mcp", map[string]string{
		"X-Dibs-Service-Credential": key, "MCP-Protocol-Version": version,
	}, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "send", "arguments": args},
	})
	result, _ := out["result"].(map[string]any)
	content, _ := result["content"].([]any)
	if status != http.StatusOK || len(content) != 1 {
		t.Fatalf("send setup HTTP%d invalid envelope", status)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(content[0].(map[string]any)["text"].(string)), &payload); err != nil {
		t.Fatal(err)
	}
	return payload
}
