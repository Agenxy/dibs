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
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/serviceauth"
)

func TestServiceHTTPDiscoveryPreservesOrdinarySessionsAndBridgeDiagnostics(t *testing.T) {
	bootstrap, eng := serviceSenderFixture(t)
	token := registerOn(t, bootstrap, "2026-07-28", "isolation-admin")
	registerOn(t, bootstrap, "2026-07-28", "isolation-recipient")
	if _, err := eng.GrantRole(t.Context(), "isolation-admin", core.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	minted := serviceSenderCall(t, bootstrap, "2026-07-28", map[string]any{"token": token, "action": "add", "name": "isolated service", "recipients": []string{"isolation-recipient"}})
	credential, ok := minted["credential"].(string)
	if !ok || credential == "" {
		t.Fatal("setup: service credential was not minted")
	}
	server := New(eng)
	clients := new(localtransport.Clients)
	srv := httptest.NewUnstartedServer(clients.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if key := r.Header.Get(serviceauth.Header); key != "" {
			ctx, err := eng.AuthenticateService(r.Context(), key)
			if err != nil {
				t.Error("setup: service auth failed", err)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			r = r.WithContext(ctx)
		}
		server.ServeHTTP(w, r)
	})))
	srv.Config.ConnContext, srv.Config.ConnState = clients.ConnContext, clients.ConnState
	srv.StartTLS()
	t.Cleanup(srv.Close)
	call := func(version, method, session, key string, params map[string]any) (http.Header, map[string]any) {
		t.Helper()
		body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, srv.URL, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("MCP-Protocol-Version", version)
		if key != "" {
			req.Header.Set(serviceauth.Header, key)
		}
		if session != "" {
			req.Header.Set("Mcp-Session-Id", session)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatal("setup: HTTP RPC failed", err, resp.StatusCode)
		}
		return resp.Header.Clone(), out
	}
	headers, out := call("2025-11-25", "initialize", "", "", map[string]any{
		"protocolVersion": "2025-11-25", "clientInfo": map[string]any{"name": "ordinary"},
		"_meta": map[string]any{BridgePIDMetaKey: 12345, BridgeStartMetaKey: "ordinary-fixture"},
	})
	ordinary := headers.Get("Mcp-Session-Id")
	if ordinary == "" || out["error"] != nil {
		t.Fatal("positive control: ordinary initialize did not allocate its session")
	}
	_, out = call("2025-11-25", "resources/subscribe", ordinary, "", map[string]any{"uri": "dibs://board"})
	if out["error"] != nil || !server.legacy.get(ordinary).board {
		t.Fatal("positive control: ordinary legacy subscription was not established")
	}
	allocated := false
	for i := 0; i <= maxSessions; i++ {
		version, method := "2026-07-28", "server/discover"
		if i%2 == 1 {
			version, method = "2025-11-25", "initialize"
		}
		h, out := call(version, method, ordinary, credential, map[string]any{"protocolVersion": version})
		if out["error"] != nil {
			t.Fatal("service discovery failed")
		}
		allocated = allocated || h.Get("Mcp-Session-Id") != ""
	}
	if allocated || !server.legacy.get(ordinary).board {
		t.Error("service discovery allocated shared sessions or evicted ordinary legacy subscription state")
	}
	_, out = call("2025-11-25", "ping", ordinary, credential, map[string]any{"_meta": map[string]any{BridgePIDMetaKey: 99999, BridgeStartMetaKey: "refused-service"}})
	if out["error"] == nil {
		t.Fatal("service identity metadata was not refused")
	}
	ordinaryObserved := false
	for _, client := range clients.Snapshot() {
		ordinaryObserved = ordinaryObserved || client.BridgePID == 12345
		if client.BridgePID == 99999 {
			t.Error("refused service input mutated private bridge diagnostics")
		}
	}
	if !ordinaryObserved {
		t.Error("ordinary bridge diagnostic positive control was lost")
	}
}
