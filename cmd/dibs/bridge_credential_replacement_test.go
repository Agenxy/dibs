// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"testing"
)

func TestCustodyRepairsExplicitSameSeatToken(t *testing.T) {
	f, id := newCustodyFixture(t, "2.1.353")
	saved := savedRecoveryCredential(t, f, "old-worker")
	if saved.Token == "" || saved.Nonce == "" || saved.NameSerial == 0 {
		t.Fatal("setup: the managed registration did not save its credentials")
	}

	// Rotate through the real board outside the bridge, as a separate client
	// recovering this same standing seat would do.
	resumed := f.direct(t, "resume", map[string]any{"nonce": saved.Nonce, "resume_id": "fixture-token-replacement"})
	replacement, _ := resumed["token"].(string)
	if resumed["agent_id"] != id || replacement == "" || replacement == saved.Token {
		t.Fatal("setup: resume did not replace the token for the same seat")
	}
	old := f.direct(t, "check_in", map[string]any{"token": saved.Token})
	if old["code"] != "E_BAD_TOKEN" {
		t.Fatal("setup: the board did not refuse the old token")
	}
	if got := f.direct(t, "check_in", map[string]any{"token": replacement}); got["ok"] != true {
		t.Fatal("setup: the board did not accept the new token")
	}

	got := custodyFixtureCall(t, f, "check_in", map[string]any{"token": replacement})
	if raw := marshalFixtureResult(t, got); bytes.Contains(raw, []byte(replacement)) {
		t.Fatal("the bridge returned the replacement token")
	}
	if got["ok"] != true {
		t.Error("explicit check_in did not reach the same managed seat")
	}
	after := savedRecoveryCredential(t, f, "old-worker")
	if after.Token != replacement || after.Agent != id || after.Nonce != saved.Nonce {
		t.Error("the bridge did not save the confirmed token with its original seat and nonce")
	}
	checkpoint := custodyFixtureCall(t, f, "check_in", map[string]any{})
	if checkpoint["ok"] != true {
		t.Error("token-less check_in still uses the stale binding")
	}
}

func TestCustodyRefusesDifferentSeatToken(t *testing.T) {
	f, id := newCustodyFixture(t, "2.1.353")
	saved := savedRecoveryCredential(t, f, "old-worker")
	other := f.direct(t, "register", map[string]any{"name": "separate-fixture"})
	foreign, _ := other["token"].(string)
	if other["agent_id"] == nil || other["agent_id"] == id || foreign == "" {
		t.Fatal("setup: board did not issue a token for a separate seat")
	}
	got := custodyFixtureCall(t, f, "check_in", map[string]any{"token": foreign})
	if got["rpc_error"] == nil || bytes.Contains(marshalFixtureResult(t, got), []byte(foreign)) {
		t.Fatal("the bridge did not refuse the separate token privately")
	}
	after := savedRecoveryCredential(t, f, "old-worker")
	if after.Agent != saved.Agent || after.Token != saved.Token || after.Nonce != saved.Nonce {
		t.Fatal("the unrelated token changed the saved binding")
	}
	if checkpoint := custodyFixtureCall(t, f, "check_in", map[string]any{}); checkpoint["ok"] != true {
		t.Fatal("the original seat did not survive the refused replacement")
	}
}
