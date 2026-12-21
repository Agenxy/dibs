// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
)

func TestVerifiedBridgeAcceptsItsRememberedNonce(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("verified Unix credentials")
	}
	f := newRecoveryStdioMode(t, "", "", true)
	t.Setenv("HOME", f.dir)
	f.exchange("initialize", map[string]any{
		"protocolVersion": "2025-11-25", "clientInfo": map[string]any{"name": "claude-code", "version": "2.1.310"},
	})
	folder := principalDirectory(f.dir)
	verified := func(tool, child string, args map[string]any) map[string]any {
		t.Helper()
		lane, ok := readPrincipalLane(filepath.Join(folder, "lane-"+recoveryFixtureThread), recoveryFixtureThread)
		if !ok || len(stampPrincipalInput(folder, recoveryFixtureThread, lane, tool, child, args, time.Now())) == 0 {
			t.Fatal("fixture could not stamp the actual bridge lane")
		}
		return f.call(tool, args)
	}
	const name = "remembered-fixture"
	first := verified("register", "", map[string]any{"name": name})
	id, _ := first["agent_id"].(string)
	if id == "" || first["credential_mode"] != "bridge" || first["nonce"] != nil || first["token"] != nil {
		t.Fatal("fixture did not open a managed mailbox")
	}
	saved, err := readBridgeCredentialMap(filepath.Join(f.dir, scopedNonceStore))
	if err != nil {
		t.Fatal(err)
	}
	var nonce string
	for _, value := range saved {
		var record struct{ Agent, Nonce string }
		if json.Unmarshal([]byte(value), &record) == nil && record.Agent == id {
			nonce = record.Nonce
		}
	}
	if nonce == "" {
		t.Fatal("fixture did not save a recovery nonce")
	}
	sameMailbox := func(tool string, args map[string]any) {
		t.Helper()
		result := verified(tool, "", args)
		if result["agent_id"] != id || result["credential_mode"] != "bridge" ||
			result["nonce"] != nil || result["token"] != nil {
			t.Fatalf("%s did not keep the same private mailbox", tool)
		}
	}
	sameMailbox("register", map[string]any{"name": name, "nonce": nonce})
	sameMailbox("register", map[string]any{"nonce": nonce})
	sameMailbox("resume", map[string]any{"nonce": nonce})

	refusal := verified("register", "", map[string]any{"name": "wrong-fixture-name", "nonce": nonce})
	wire, err := json.Marshal(refusal)
	if err != nil || refusal["rpc_error"] == nil || !strings.Contains(string(wire), "saved name and no nonce") ||
		refusal["agent_id"] != nil || refusal["token"] != nil {
		t.Fatal("a different name did not receive the saved-name recovery hint")
	}
	for _, denied := range []map[string]any{
		f.call("resume", map[string]any{"nonce": nonce}),
		verified("resume", "child-fixture", map[string]any{"nonce": nonce}),
		verified("register", "", map[string]any{"name": name, "nonce": nonce, "parent": "parent-fixture"}),
		verified("register", "", map[string]any{"name": name, "nonce": nonce, "recover_from": "other-fixture"}),
	} {
		if denied["rpc_error"] == nil || denied["agent_id"] != nil || denied["token"] != nil {
			t.Fatal("an unstamped, child or separate recovery call used the managed nonce")
		}
	}
}
