// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestCustodyRepairsExplicitSameSeatToken(t *testing.T) {
	f, id := newCustodyFixture(t, "2.1.353")
	saved := savedRecoveryCredential(t, f, "old-worker")
	if saved.Token == "" || saved.Nonce == "" || saved.NameSerial == 0 {
		t.Fatal("setup: the managed registration did not save its credentials")
	}

	replacement := rotateFixtureToken(t, f, id, saved)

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

func TestCustodyKeepsBindingOnUncertainOrSupersededTokenProof(t *testing.T) {
	for _, mode := range []string{"truncated receipt", "different incarnation", "concurrent save"} {
		t.Run(mode, func(t *testing.T) {
			f, id := newCustodyFixture(t, "2.1.353")
			saved := savedRecoveryCredential(t, f, "old-worker")
			replacement := rotateFixtureToken(t, f, id, saved)
			expected := saved.Token
			const concurrent = "fixture-concurrent-binding"
			if mode == "concurrent save" {
				expected = concurrent
			}
			var observed atomic.Bool
			prove := func(w http.ResponseWriter, receipt *httptest.ResponseRecorder) {
				var envelope struct {
					ID     string
					Result map[string]any
				}
				if json.Unmarshal(receipt.Body.Bytes(), &envelope) != nil || envelope.Result["agent_id"] != id {
					t.Error("setup: the real board did not confirm the replacement")
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				observed.Store(true)
				switch mode {
				case "truncated receipt":
					body := receipt.Body.Bytes()
					_, _ = w.Write(body[:len(body)/2])
				case "different incarnation":
					envelope.Result["created_serial"] = saved.NameSerial + 1
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0", "id": envelope.ID, "result": envelope.Result,
					})
				case "concurrent save":
					store := newBridgeCredentialStore(f.dir, "claude:"+recoveryFixtureThread, "recovery-host")
					if _, err := store.change(func(current *bridgeCredential) (bool, error) {
						current.Token = concurrent
						return true, nil
					}); err != nil {
						t.Error("setup: concurrent writer could not replace the saved token")
						w.WriteHeader(http.StatusBadGateway)
						return
					}
					_, _ = w.Write(receipt.Body.Bytes())
				}
			}
			f.tokenProof.Store(&prove)
			got := custodyFixtureCall(t, f, "check_in", map[string]any{"token": replacement})
			if !observed.Load() || got["rpc_error"] == nil ||
				bytes.Contains(marshalFixtureResult(t, got), []byte(replacement)) {
				t.Fatal("the bridge did not privately refuse after the confirmation fixture ran")
			}
			after := savedRecoveryCredential(t, f, "old-worker")
			if after.Agent != id || after.Token != expected || after.Nonce != saved.Nonce {
				t.Fatal("a refused or superseded confirmation changed the saved binding")
			}
		})
	}
}

func TestCustodyDoesNotRepairTokenAcrossBoards(t *testing.T) {
	f, id := newCustodyFixture(t, "2.1.353")
	saved := savedRecoveryCredential(t, f, "old-worker")
	replacement := rotateFixtureToken(t, f, id, saved)
	writeJoinFixture(t, filepath.Join(f.dir, "node_id"), "different-board\n")
	var queried atomic.Bool
	prove := func(w http.ResponseWriter, _ *httptest.ResponseRecorder) {
		queried.Store(true)
		w.WriteHeader(http.StatusBadGateway)
	}
	f.tokenProof.Store(&prove)
	got := custodyFixtureCall(t, f, "check_in", map[string]any{"token": replacement})
	if queried.Load() || got["rpc_error"] == nil {
		t.Fatal("the bridge did not refuse the changed board before checking the credential")
	}
	after := savedRecoveryCredential(t, f, "old-worker")
	if after.Agent != id || after.Token != saved.Token || after.Nonce != saved.Nonce {
		t.Fatal("a different board changed the saved binding")
	}
}

func rotateFixtureToken(t *testing.T, f *recoveryStdio, id string, saved bridgeCredential) string {
	t.Helper()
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
	return replacement
}
