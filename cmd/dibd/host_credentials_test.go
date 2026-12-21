// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/hostauth"
)

func TestJoinedHostIdentity(t *testing.T) {
	f := newCloudFixture(t)
	human := registerHumanAPI(http.NewServeMux(), f.eng, nil, t.TempDir())
	join := httptest.NewTLSServer(joinedOnlyHandler(f.eng, "board-secret", human))
	defer join.Close()

	admin := map[string]string{"X-Dibs-Local": "board-secret", "X-Dibs-Admin": "operator-proof"}
	status, added := f.post(f.private, "/api/admin/host-credentials", admin,
		map[string]string{"action": "add", "host_id": "identity-host", "label": "private label"})
	key, _ := added["credential"].(string)
	if status != http.StatusOK || key == "" {
		t.Fatalf("enrollment failed: HTTP %d", status)
	}
	unknown, _, err := hostauth.New()
	if err != nil {
		t.Fatal(err)
	}
	// Enrollment is the only host action so far. No agent or wake was created.
	for _, listener := range []*httptest.Server{f.private, join} {
		checkJoinedHostIdentity(t, listener, http.MethodGet, key, http.StatusOK, f.eng.NodeID())
		checkJoinedHostIdentity(t, listener, http.MethodGet, unknown, http.StatusUnauthorized, "")
		checkJoinedHostIdentity(t, listener, http.MethodGet, "", http.StatusUnauthorized, "")
		checkJoinedHostIdentity(t, listener, http.MethodPost, key, http.StatusForbidden, "")
	}
	status, _ = f.post(f.private, "/api/admin/host-credentials", admin,
		map[string]string{"action": "revoke", "host_id": "identity-host"})
	if status != http.StatusOK {
		t.Fatalf("revocation failed: HTTP %d", status)
	}
	for _, listener := range []*httptest.Server{f.private, join} {
		checkJoinedHostIdentity(t, listener, http.MethodGet, key, http.StatusUnauthorized, "")
	}
}

func checkJoinedHostIdentity(t *testing.T, listener *httptest.Server, method, key string, want int, nodeID string) {
	t.Helper()
	req, err := http.NewRequest(method, listener.URL+"/api/host-identity?host_id=other-host", nil)
	if err != nil {
		t.Fatal(err)
	}
	if key == "" {
		req.Header.Set("X-Dibs-Local", "board-secret")
	} else {
		req.Header.Set(hostauth.Header, key)
	}
	resp, err := listener.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != want {
		t.Fatalf("%s host identity: got HTTP %d, want %d", method, resp.StatusCode, want)
	}
	if want == http.StatusOK {
		var body map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || len(body) != 2 ||
			body["host_id"] != "identity-host" || body["node_id"] != nodeID ||
			resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatal("identity must return only the authenticated HostID and hub node ID without caching")
		}
	}
}

func TestHostCredentialHTTPSAdmissionAndLiveWakeRevocation(t *testing.T) {
	f := newCloudFixture(t)
	f.private.Client().Timeout = 6 * time.Second
	admin := map[string]string{"X-Dibs-Local": "board-secret", "X-Dibs-Admin": "operator-proof"}
	add := func(id string) string {
		t.Helper()
		status, data := f.post(f.private, "/api/admin/host-credentials", admin,
			map[string]string{"action": "add", "host_id": id, "label": id})
		credential, _ := data["credential"].(string)
		if status != http.StatusOK || !strings.HasPrefix(credential, "dibs_host_v1_") {
			t.Fatalf("host enrollment did not issue a credential: HTTP %d", status)
		}
		return credential
	}
	hostA, hostB := add("test-host-a"), add("test-host-b")
	call := func(credential, version, method, name string, args, meta map[string]any) map[string]any {
		t.Helper()
		status, data := f.post(f.private, "/mcp",
			map[string]string{"X-Dibs-Host-Credential": credential, "MCP-Protocol-Version": version},
			map[string]any{
				"jsonrpc": "2.0", "id": 1, "method": method,
				"params": map[string]any{"name": name, "arguments": args, "_meta": meta},
			})
		if status != http.StatusOK {
			t.Fatalf("%s: HTTP %d %v", name, status, data)
		}
		return data
	}
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		t.Run(version, func(t *testing.T) {
			register := call(hostA, version, "tools/call", "register",
				map[string]any{"name": "host-scoped-" + version, "nonce": "nonce-test-" + version}, nil)
			token := extractHostTestToken(t, register)
			for _, tool := range []string{"check_in", "inbox"} {
				good := call(hostA, version, "tools/call", tool, map[string]any{"token": token}, nil)
				foreign := call(hostB, version, "tools/call", tool, map[string]any{"token": token}, nil)
				if hostToolFailed(good) || !hostToolFailed(foreign) {
					t.Fatalf("%s did not enforce host ownership on both paths", tool)
				}
			}
			recovery := call(hostB, version, "tools/call", "register",
				map[string]any{"name": "host-scoped-" + version, "nonce": "nonce-test-" + version}, nil)
			foreignHost := call(hostB, version, "tools/call", "register",
				map[string]any{"name": "foreign-host"}, map[string]any{"com.dibs/host": "test-host-a"})
			if !hostToolFailed(recovery) || !hostToolFailed(foreignHost) {
				t.Fatal("a foreign host could recover or assert another host")
			}
		})
	}
	headers := map[string]string{"X-Dibs-Host-Credential": hostA}
	status, _ := f.post(f.private, "/api/admin/host-credentials", headers, map[string]string{"action": "list"})
	if status != http.StatusForbidden {
		t.Errorf("host credential reached /api/admin/host-credentials: HTTP %d", status)
	}
	for _, route := range []string{"/api/messages", "/api/logs"} {
		if got := hostRouteStatus(t, f, route, admin); got != http.StatusOK {
			t.Fatalf("fixture's authorized %s route did not run: HTTP %d", route, got)
		}
		if got := hostRouteStatus(t, f, route, headers); got != http.StatusForbidden {
			t.Errorf("host credential reached %s: HTTP %d", route, got)
		}
	}
	for _, route := range []string{"/api/wake-owed", "/api/wake-result"} {
		status, _ := f.post(f.private, route, headers, map[string]any{"id": 1, "host": "test-host-b"})
		if status != http.StatusForbidden {
			t.Errorf("host credential reached another host's wake on %s: HTTP %d", route, status)
		}
	}
	wrongListen := call(hostB, "2026-07-28", "subscriptions/listen", "", nil, map[string]any{"com.dibs/host": "test-host-a"})
	if wrongListen["error"] == nil {
		t.Fatal("wake subscription accepted a foreign asserted host")
	}
	c := f.private.Client()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := http.NewRequestWithContext(ctx, http.MethodPost, f.private.URL+"/mcp", bytes.NewBufferString(
		`{"jsonrpc":"2.0","id":2,"method":"subscriptions/listen","params":{"_meta":{"com.dibs/host":"test-host-a"},"notifications":{"resourceSubscriptions":["dibs://wake"]}}}`))
	if err != nil {
		t.Fatal(err)
	}
	stream.Header.Set("X-Dibs-Host-Credential", hostA)
	stream.Header.Set("MCP-Protocol-Version", "2026-07-28")
	stream.Header.Set("Accept", "application/json, text/event-stream")
	stream.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(stream)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	r := bufio.NewReader(resp.Body)
	line, err := r.ReadString('\n')
	if err != nil || !strings.Contains(line, "subscriptions/acknowledged") {
		t.Fatalf("expected a live wake stream before revocation: HTTP %d %v", resp.StatusCode, err)
	}
	status, _ = f.post(f.private, "/api/admin/host-credentials", admin,
		map[string]string{"action": "revoke", "host_id": "test-host-a"})
	if status != http.StatusOK {
		t.Fatalf("revoke: HTTP %d", status)
	}
	if _, err = io.ReadAll(r); err != nil {
		t.Fatalf("wake stream did not close cleanly on revocation: %v", err)
	}
	status, _ = f.post(f.private, "/mcp", headers, map[string]any{"jsonrpc": "2.0", "id": 3, "method": "ping"})
	if status != http.StatusUnauthorized {
		t.Fatalf("revoked key passed its next request: HTTP %d", status)
	}
	replacement := add("test-host-a")
	if replacement == hostA {
		t.Fatal("reissue returned the revoked credential")
	}
}

func hostRouteStatus(t *testing.T, f *cloudFixture, route string, headers map[string]string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, f.private.URL+route, nil)
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := f.private.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode
}

func hostToolFailed(data map[string]any) bool {
	result, _ := data["result"].(map[string]any)
	return data["error"] != nil || result == nil || result["isError"] == true
}

func extractHostTestToken(t *testing.T, data map[string]any) string {
	t.Helper()
	result, _ := data["result"].(map[string]any)
	structured, _ := result["structuredContent"].(map[string]any)
	if structured == nil {
		content, _ := result["content"].([]any)
		if len(content) != 0 {
			block, _ := content[0].(map[string]any)
			raw, _ := block["text"].(string)
			_ = json.Unmarshal([]byte(raw), &structured)
		}
	}
	token, _ := structured["token"].(string)
	if token == "" {
		t.Fatal("registration on the credential's own host did not return a token")
	}
	return token
}
