// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/humanauthoritytest"
)

// Real 2026 stateless dispatch first, then the transitional legacy session.
// Unknown callers are safe negative controls even without the new gate: the
// old attribution check refuses them before reaching a real presence helper.
func TestHumanAuthorityProtectedMCPUnlockRefusesUnknownCaller(t *testing.T) {
	server, eng := humanAuthorityMCPFixture(t)
	t.Run("2026", func(t *testing.T) {
		assertHumanAuthorityMCPRefusal(t, toolCall(t, server, "human_unlock",
			map[string]any{"token": "unknown-fixture-caller"}))
	})
	t.Run("2025", func(t *testing.T) {
		assertHumanAuthorityMCPRefusal(t, humanAuthorityLegacyUnlock(t, server, "unknown-fixture-caller"))
	})
	if eng.HumanIdentity() != "" {
		t.Fatal("refused unlock lazily created the human identity")
	}
}

func humanAuthorityMCPFixture(t *testing.T) (*httptest.Server, *engine.Engine) {
	t.Helper()
	isolateHumanAuthorityContractHome(t)
	eng := humanauthoritytest.Start(t, core.HumanAuthorityPolicy{
		Protected: true, BoardID: "fixture-board", Generation: 1,
	})
	server := httptest.NewServer(New(eng))
	t.Cleanup(server.Close)
	return server, eng
}

func assertHumanAuthorityMCPRefusal(t *testing.T, result map[string]any) {
	t.Helper()
	hint, _ := result["hint"].(string)
	if result["__is_error"] != true || result["code"] != "E_HUMAN_AUTHORITY" || hint == "" {
		t.Fatalf("protected MCP refusal missing: code=%v error=%v hint=%q",
			result["code"], result["__is_error"], hint)
	}
	if result["token"] != nil || result["unlocked"] == true {
		t.Fatal("protected MCP caller received legacy human authority")
	}
}

func humanAuthorityLegacyUnlock(t *testing.T, server *httptest.Server, token string) map[string]any {
	t.Helper()
	session := legacyHandshake(t, server)
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "human_unlock", "arguments": map[string]any{"token": token}},
	})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("MCP-Protocol-Version", "2025-11-25")
	req.Header.Set("Mcp-Session-Id", session)
	response, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var result struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || len(result.Result.Content) != 1 {
		t.Fatal("legacy call did not return one MCP tool result")
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(result.Result.Content[0].Text), &payload); err != nil {
		t.Fatal(err)
	}
	payload["__is_error"] = result.Result.IsError
	return payload
}
