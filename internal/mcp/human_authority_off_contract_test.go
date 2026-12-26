// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"path/filepath"
	"testing"
)

// Actual modern MCP HTTP parsing/dispatch, not a call to humanUnlock. An
// unknown caller is refused before any real presence helper can be invoked.
func TestHumanAuthorityOffMCPUnlockRefusalContract(t *testing.T) {
	isolateHumanAuthorityContractHome(t)
	server, _, _ := newServerWithEngine(t)
	result := toolCall(t, server, "human_unlock", map[string]any{"token": "fixture-unknown-caller"})
	const reason = "human_unlock needs your agent token: the sheet this raises names " +
		"who is asking, and an unidentified caller is exactly what a person " +
		"should not be asked to approve"
	if result["ok"] != false || result["why"] != reason ||
		result["hint"] != "register first, then call this with the token register gave you" {
		t.Fatalf("OFF MCP unlock refusal contract changed: ok=%v why=%v hint=%v",
			result["ok"], result["why"], result["hint"])
	}
	if result["token"] != nil || result["unlocked"] == true {
		t.Fatal("unknown caller received human authority")
	}
}

func isolateHumanAuthorityContractHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DIBS_DIR", filepath.Join(home, "fixture-profile"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("DIBS_NOTIFY", "")
}
