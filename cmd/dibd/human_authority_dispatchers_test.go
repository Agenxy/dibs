// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/mcp"
)

func TestHumanAuthorityHTTPFallbackDispatch(t *testing.T) {
	eng, _, handler := protectedBrowserPrivateFixture(t)
	// The Unix listener's outer mux forwards "/" to the same private HTTP
	// handler as the loopback listener. Cover both a private leaf and an
	// observer leaf through that production fallback.
	handler = localBackupHandler(t.Context(), t.TempDir(), Config{}, eng, nil, nil, handler)
	for _, path := range []string{"/", "/api/messages"} {
		refusal := authorityReadRoute(t, handler, http.MethodGet, path)
		var payload struct{ Code, Hint string }
		if err := json.Unmarshal(refusal.Body.Bytes(), &payload); err != nil ||
			refusal.Code != http.StatusForbidden || payload.Code != "E_HUMAN_AUTHORITY" || payload.Hint == "" {
			t.Fatalf("%s through the fallback was not refused, HTTP %d, code %q", path, refusal.Code, payload.Code)
		}
	}
	observe := authorityReadRoute(t, handler, http.MethodGet, "/api/board")
	if observe.Code != http.StatusOK || !bytes.Contains(observe.Body.Bytes(), []byte(`"agents"`)) {
		t.Fatalf("observer leaf through the fallback did not return the board, HTTP %d", observe.Code)
	}
}

func TestHumanAuthorityLocalMCPDispatch(t *testing.T) {
	eng, _, _ := protectedBrowserPrivateFixture(t)
	_, humanToken, err := eng.HumanAgent(t.Context())
	if err != nil || humanToken == "" {
		t.Fatal("fixture did not produce a historical human bearer:", err)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcp.New(eng))
	gate := newAuthGate("fixture-secret", "", "127.0.0.1:4777")
	gate.hostCredentials = eng
	server := httptest.NewServer(gate.wrap(mux))
	t.Cleanup(server.Close)
	headers := map[string]string{"X-Dibs-Local": "fixture-secret"}

	reader := mcpDispatcherTool(t, server, headers, "register",
		map[string]any{"name": "mcp-dispatch-fixture", "nonce": "mcp-dispatch-fixture-nonce"})
	token, _ := reader["token"].(string)
	if token == "" {
		t.Fatal("ordinary coordination did not reach the MCP writer")
	}
	if settings := mcpDispatcherTool(t, server, headers, "settings", map[string]any{"token": token}); settings["settings"] == nil {
		t.Fatal("ordinary agent did not reach the existing settings read")
	}
	for _, name := range []string{"settings", "inbox"} {
		result := mcpDispatcherTool(t, server, headers, name, map[string]any{"token": humanToken})
		if result["code"] != "E_HUMAN_AUTHORITY" || result["hint"] == "" || result["settings"] != nil {
			t.Errorf("historical human bearer reached %s, code %v", name, result["code"])
		}
	}
}

func TestHumanAuthorityJoinedMCPDispatch(t *testing.T) {
	var hostCredential string
	eng, _, _ := protectedBrowserFixtureWithHistory(t, func(old *engine.Engine) {
		row, err := old.HostCredentialByHuman(t.Context(), "add", "dispatcher-fixture-host", "Dispatcher fixture")
		hostCredential, _ = row["credential"].(string)
		if err != nil || hostCredential == "" {
			t.Fatal("fixture host enrollment failed:", err)
		}
	})
	human := registerHumanAPI(http.NewServeMux(), eng, nil, t.TempDir())
	server := httptest.NewTLSServer(joinedOnlyHandler(eng, "fixture-task-key", human))
	t.Cleanup(server.Close)
	headers := map[string]string{hostauth.Header: hostCredential}
	result := mcpDispatcherTool(t, server, headers, "register",
		map[string]any{"name": "joined-dispatch-fixture", "nonce": "joined-dispatch-fixture-nonce"})
	token, _ := result["token"].(string)
	if token == "" {
		t.Fatalf("enrolled host could not register an agent, code %v", result["code"])
	}
	result = mcpDispatcherTool(t, server, headers, "human_unlock", map[string]any{"token": token})
	if result["code"] != "E_HOST_SCOPE" || result["hint"] == "" {
		t.Fatalf("joined host did not receive its scoped refusal, code %v", result["code"])
	}
	result = mcpDispatcherTool(t, server, headers, "inbox", map[string]any{"token": token})
	if result["code"] != nil {
		t.Fatalf("joined agent inbox request was refused, code %v", result["code"])
	}
}

func mcpDispatcherTool(t *testing.T, server *httptest.Server, headers map[string]string, tool string, args map[string]any) map[string]any {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": args},
	})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/mcp", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var wire struct {
		Result struct{ Content []struct{ Text string } }
	}
	if err := json.NewDecoder(res.Body).Decode(&wire); err != nil ||
		res.StatusCode != http.StatusOK || len(wire.Result.Content) != 1 {
		t.Fatalf("%s did not return one MCP result, HTTP %d", tool, res.StatusCode)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(wire.Result.Content[0].Text), &out); err != nil {
		t.Fatalf("%s did not return JSON tool content", tool)
	}
	return out
}
