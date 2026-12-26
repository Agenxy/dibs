//go:build dibdev

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"testing"

	"github.com/agenxy/dibs/internal/humanauth"
)

// The existing compiled presence mock makes the old accepted path safe to
// drive. It is never proof of presence, independent enrollment, or custody.
func TestHumanAuthorityProtectedMCPUnlockRefusesLegacyPresence(t *testing.T) {
	server, eng := humanAuthorityMCPFixture(t)
	t.Setenv("DIBS_PRESENCE_MOCK", "verified")
	if !humanauth.Mocked() {
		t.Fatal("fixture must never reach a real presence helper")
	}
	registered := toolCall(t, server, "register", map[string]any{
		"name": "protected-panel-caller", "nonce": "protected-panel-fixture",
	})
	token, _ := registered["token"].(string)
	if registered["__is_error"] == true || token == "" || !eng.CallerIsKnown(t.Context(), token) {
		t.Fatal("fixture caller was not actually registered")
	}
	t.Run("2026", func(t *testing.T) {
		assertHumanAuthorityMCPRefusal(t, toolCall(t, server, "human_unlock", map[string]any{"token": token}))
	})
	t.Run("2025", func(t *testing.T) {
		assertHumanAuthorityMCPRefusal(t, humanAuthorityLegacyUnlock(t, server, token))
	})
	if eng.HumanIdentity() != "" {
		t.Fatal("refused mocked presence created a human bearer")
	}
}
