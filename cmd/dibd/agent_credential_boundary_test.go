// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/mcp"
)

func TestAgentCredentialsNeedTransportAuthority(t *testing.T) {
	f := newCloudFixture(t)
	const nonce = "boundary-fixture-private-nonce"
	row := f.tool(false, "register", map[string]any{"name": "private-fixture", "nonce": nonce})
	token, _ := row["token"].(string)
	if token == "" {
		t.Fatal("private fixture did not register")
	}
	human := registerHumanAPI(http.NewServeMux(), f.eng, nil, t.TempDir())
	join := httptest.NewTLSServer(joinedOnlyHandler(f.eng, "board-secret", human))
	defer join.Close()
	payload := func(name string, args map[string]any) map[string]any {
		return map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": name, "arguments": args},
		}
	}
	for _, route := range []*httptest.Server{f.private, join, f.public} {
		for _, rpc := range []map[string]any{
			payload("inbox", map[string]any{"token": token}),
			payload("register", map[string]any{"name": "private-fixture", "nonce": nonce}),
			payload("resume", map[string]any{"nonce": nonce, "resume_id": "fixture"}),
		} {
			status, _ := f.post(route, "/mcp", map[string]string{"Authorization": "Bearer " + token}, rpc)
			if status != http.StatusUnauthorized {
				t.Fatalf("a mailbox credential without transport authority received HTTP %d", status)
			}
		}
	}
	if got := f.tool(true, "inbox", map[string]any{"token": token}); got["code"] != "E_INVITE_SCOPE" {
		t.Fatal("a valid invitation was accepted for a private mailbox")
	}
}

func TestCredentialRotationThroughTheJoinedListener(t *testing.T) {
	f := newCloudFixture(t)
	human := registerHumanAPI(http.NewServeMux(), f.eng, nil, t.TempDir())
	join := httptest.NewTLSServer(joinedOnlyHandler(f.eng, "board-secret", human))
	defer join.Close()
	enroll := func(id string) string {
		t.Helper()
		status, reply := f.post(f.private, "/api/admin/host-credentials",
			map[string]string{"X-Dibs-Local": "board-secret", "X-Dibs-Admin": "operator-proof"},
			map[string]string{"action": "add", "host_id": id, "label": id})
		key, _ := reply["credential"].(string)
		if status != http.StatusOK || key == "" {
			t.Fatal("fixture enrollment failed")
		}
		return key
	}
	key, wrong := enroll("rotation-off-host"), enroll("rotation-other-host")
	const name, session = "joined-fixture", "fixture-session"
	status, registered := f.post(join, "/mcp", map[string]string{
		hostauth.Header: key, "MCP-Protocol-Version": "2026-07-28",
	}, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{
			"name":      "register",
			"arguments": map[string]any{"name": name, "nonce": "fixture-old-recovery", "session_id": session},
		},
	})
	result, _ := registered["result"].(map[string]any)
	content, _ := result["content"].([]any)
	if status != http.StatusOK || len(content) != 1 {
		t.Fatal("joined registration did not return a receipt")
	}
	entry, _ := content[0].(map[string]any)
	body, _ := entry["text"].(string)
	var saved struct{ Token string }
	if err := json.Unmarshal([]byte(body), &saved); err != nil {
		t.Fatal("joined registration receipt was not JSON")
	}
	token := saved.Token
	if token == "" {
		t.Fatal("joined mailbox was not registered")
	}
	nextToken, nextNonce := strings.Repeat("8", 64), strings.Repeat("9", 64)
	params := mcp.CredentialRotationParams{
		AgentID: name, SessionID: session, Token: token, NewToken: nextToken, NewNonce: nextNonce,
		ExpectedGeneration: new(uint64),
	}
	for _, test := range []struct {
		credential string
		accepted   bool
	}{{wrong, false}, {key, true}} {
		status, reply := f.post(join, "/mcp", map[string]string{
			hostauth.Header: test.credential, "MCP-Protocol-Version": "2026-07-28",
		}, map[string]any{"jsonrpc": "2.0", "id": 1, "method": mcp.CredentialRotationMethod, "params": params})
		if (status == http.StatusOK && reply["result"] != nil) != test.accepted {
			t.Fatalf("joined credential rotation acceptance mismatch: HTTP %d", status)
		}
	}
}

func TestAgentCredentialInventoryShowsOnlyExplicitNames(t *testing.T) {
	f := newCloudFixture(t)
	for i := 9; i >= 0; i-- {
		name := fmt.Sprintf("explicit-fixture-%02d", i)
		explicit := f.tool(false, "register", map[string]any{"name": name, "nonce": name + "-recovery"})
		if explicit["token"] == nil {
			t.Fatal("explicit fixture did not register")
		}
	}
	closed := f.tool(false, "register", map[string]any{"name": "closed-fixture", "nonce": "closed-fixture-recovery"})
	if closed["token"] == nil {
		t.Fatal("closing fixture did not register")
	}
	f.tool(false, "check_in", map[string]any{"token": closed["token"]})
	if got := f.tool(false, "sign_off", map[string]any{"token": closed["token"]}); got["ok"] != true {
		t.Fatal("closing fixture did not sign off")
	}
	status, reply := f.post(f.private, "/mcp", map[string]string{
		"X-Dibs-Local": "board-secret", mcp.BridgeCredentialCustodyHeader: "1",
	}, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
		"name": "register", "arguments": map[string]any{"name": "managed-fixture", "nonce": "managed-fixture-recovery"},
	}})
	if status != http.StatusOK || reply["result"] == nil {
		t.Fatal("managed fixture did not register")
	}
	for _, path := range []string{"/api/agent-credentials", "/api/admin/agent-credentials"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.private.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Dibs-Local", "board-secret")
		req.Header.Set("X-Dibs-Admin", "operator-proof")
		resp, err := f.private.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var inventory map[string]any
		err = json.NewDecoder(resp.Body).Decode(&inventory)
		names, _ := inventory["explicit_names"].([]any)
		if err != nil || resp.StatusCode != http.StatusOK || inventory["explicit_count"] != float64(10) ||
			inventory["explicit_remaining"] != float64(2) || len(names) != 8 || len(inventory) != 3 {
			t.Fatalf("%s did not give the explicit count, eight names and two remaining", path)
		}
		for i, name := range names {
			if name != fmt.Sprintf("explicit-fixture-%02d", i) {
				t.Fatalf("%s did not give the first eight explicit names in order", path)
			}
		}
	}
}
