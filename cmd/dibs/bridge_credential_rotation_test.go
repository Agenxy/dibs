// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/mcp"
)

func TestBridgeRotationRecoversLostReplyAndReusesOneIntent(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("requires owner-private bridge storage")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	route := bridgeCredentialRoute{profile: bridgeProfile{dir: dir}, board: "fixture-board"}
	store := route.store("claude:fixture-session")
	const originalToken, originalNonce = "fixture-explicit-token", "fixture-explicit-nonce"
	if _, err := store.change(func(a *bridgeCredential) (bool, error) {
		*a = bridgeCredential{
			Agent: "fixture-worker", Name: "fixture-worker", Nonce: originalNonce, Token: originalToken,
			Transport: route.activation(), RotateOnAttach: true,
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var commits int
	var committed stagedBridgeRotation
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string
			Params mcp.CredentialRotationParams
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Method != mcp.CredentialRotationMethod {
			t.Error("unexpected request")
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		saved, err := store.change(nil)
		mu.Lock()
		defer mu.Unlock()
		// The board may get a request only after the pair has reached disk.
		if err != nil || saved.Rotation == nil && saved.Generation != 1 ||
			req.Params.ExpectedGeneration == nil || *req.Params.ExpectedGeneration != 0 {
			t.Error("rotation request was sent without its persisted intent")
			http.Error(w, "missing staged intent", http.StatusBadRequest)
			return
		}
		submitted := stagedBridgeRotation{Token: req.Params.NewToken, Nonce: req.Params.NewNonce}
		out := map[string]any{"id": "dibs-credential-rotation"}
		switch {
		case commits == 0 && req.Params.Token == originalToken:
			commits++
			committed = submitted
			// Drop the acknowledgement after the server has accepted.
			http.Error(w, "reply lost after commit", http.StatusBadGateway)
			return
		case commits == 1 && req.Params.Token == committed.Token && submitted == committed:
			out["result"] = map[string]any{"agent_id": "fixture-worker", "credential_generation": 1, "serial": 8}
		default:
			out["error"] = map[string]any{"data": map[string]string{"code": "E_BAD_TOKEN"}}
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer srv.Close()
	call := bridgeCredentialCall{store: store, route: route, session: "fixture-session"}
	bridge := func() *bridgeBootstrap {
		return &bridgeBootstrap{ctx: t.Context(), client: srv.Client(), endpoint: srv.URL}
	}
	if _, err := bridge().reconcileCredentialRotation(call); err == nil {
		t.Fatal("a lost acknowledgement was mistaken for confirmation")
	}
	staged, err := store.change(nil)
	if err != nil || staged.Rotation == nil || staged.Token != originalToken {
		t.Fatal("the bridge lost its durable intent after the lost reply")
	}

	var group sync.WaitGroup
	for range 2 {
		group.Go(func() {
			record, err := bridge().reconcileCredentialRotation(call)
			if err != nil || record.Generation != 1 || record.Rotation != nil ||
				record.Nonce != staged.Rotation.Nonce || record.Token != staged.Rotation.Token {
				t.Error("concurrent recovery did not converge on the accepted pair")
			}
		})
	}
	group.Wait()
	if commits != 1 || committed.Token == originalToken {
		t.Fatal("recovery performed another credential replacement")
	}
}
