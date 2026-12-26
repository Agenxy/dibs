// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build dibdev

package mcp

import (
	"testing"

	"github.com/agenxy/dibs/internal/humanauth"
)

// Reuse the EXISTING compiled presence mock, not a new protected-policy tag.
// Assert it is active before making a call that would otherwise ask a person.
// This locks down the panel bearer dependency; it is not presence proof.
func TestHumanAuthorityOffMCPPanelBearerContract(t *testing.T) {
	isolateHumanAuthorityContractHome(t)
	t.Setenv("DIBS_PRESENCE_MOCK", "verified")
	if !humanauth.Mocked() {
		t.Fatal("fixture must never reach a real presence helper")
	}
	server, _, _ := newServerWithEngine(t)
	registered := toolCall(t, server, "register", map[string]any{
		"name": "panel-contract-requester", "nonce": "panel-off-contract",
	})
	caller, ok := registered["token"].(string)
	if !ok || caller == "" {
		t.Fatal("fixture registration returned no token")
	}
	result := toolCall(t, server, "human_unlock", map[string]any{"token": caller})
	humanToken, ok := result["token"].(string)
	if result["unlocked"] != true || result["mocked"] != true || !ok || humanToken == "" {
		t.Fatal("OFF panel no longer obtains its human bearer through the mocked MCP door")
	}
	sent := toolCall(t, server, "send", map[string]any{
		"token": humanToken, "to": "panel-contract-requester", "type": "notify", "body": "fixture panel reply",
	})
	if sent["__is_error"] == true || sent["msg_serial"] == nil {
		t.Fatalf("OFF panel bearer cannot make its ordinary call: code=%v hint=%v", sent["code"], sent["hint"])
	}
}
