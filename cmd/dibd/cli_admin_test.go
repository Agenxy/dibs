// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build dibdev && (darwin || linux)

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/cliadmin"
	"github.com/agenxy/dibs/internal/localtransport"
)

func TestCLIAdminSessionIsLocalIdleExpiringAndRevocable(t *testing.T) {
	t.Setenv("DIBS_PRESENCE_MOCK", "verified")
	client, tcp, g := cliAdminFixture(t)
	list := func(token string, want int) {
		t.Helper()
		cliAdminRequest(t, client, "POST", "/api/admin/host-credentials", "fixture-secret", token, want)
	}
	cliAdminRequest(t, tcp, "POST", cliadmin.Path, "fixture-secret", "", http.StatusUnauthorized)
	cliAdminRequest(t, client, "POST", cliadmin.Path, "", "", http.StatusUnauthorized)
	list("", http.StatusUnauthorized)

	token := openFixtureCLIAdmin(t, client)
	list(token, http.StatusOK)
	cliAdminRequest(t, client, "POST", "/api/admin/host-credentials", "", token, http.StatusUnauthorized)
	cliAdminRequest(t, tcp, "POST", "/api/admin/host-credentials", "fixture-secret", token, http.StatusUnauthorized)
	cliAdminRequest(t, client, "GET", "/api/messages", "fixture-secret", token, http.StatusUnauthorized)

	// A status check must not extend the session. Only an admin call uses it.
	g.mu.Lock()
	soon := time.Now().Add(time.Minute)
	g.cliAdmin.until = soon
	g.mu.Unlock()
	cliAdminRequest(t, client, "HEAD", cliadmin.Path, "fixture-secret", token, http.StatusNoContent)
	g.mu.Lock()
	headExpiry := g.cliAdmin.until
	g.mu.Unlock()
	if headExpiry != soon {
		t.Fatal("checking the session extended it")
	}
	list(token, http.StatusOK)
	g.mu.Lock()
	renewed := g.cliAdmin.until
	g.cliAdmin.until = time.Now().Add(-time.Second)
	g.mu.Unlock()
	if time.Until(renewed) < 9*time.Minute || time.Until(renewed) > 10*time.Minute {
		t.Fatal("admin activity did not renew the ten-minute idle window")
	}
	list(token, http.StatusUnauthorized)
	newToken := openFixtureCLIAdmin(t, client)
	list(newToken, http.StatusOK)
	cliAdminRequest(t, client, "DELETE", cliadmin.Path, "fixture-secret", newToken, http.StatusNoContent)
	list(newToken, http.StatusUnauthorized)
}

func cliAdminFixture(t *testing.T) (local, tcp *http.Client, gate *authGate) {
	t.Helper()
	dir := qShortDir(t)
	gate = newAuthGate("fixture-secret", filepath.Join(dir, "admin.hash"), "127.0.0.1:4777")
	eng, _ := testEngine(t)
	mux := http.NewServeMux()
	registerAdminAPI(mux, eng)
	handler := gate.wrap(mux)

	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	rt := server.Client()
	// Both named targets use the same wrapper. Only the Unix listener gives
	// the request kernel-authenticated local ownership.
	tcp = &http.Client{Transport: cliAdminTCPFixture{rt: rt.Transport, origin: server.URL}}
	ln, err := localtransport.Listen(dir)
	if err != nil {
		t.Fatal(err)
	}
	ipc := &http.Server{Handler: handler, ConnContext: localtransport.ConnContext, ReadHeaderTimeout: time.Second}
	go func() { _ = ipc.Serve(ln) }()
	t.Cleanup(func() { _ = ipc.Close(); _ = ln.Close() })
	local = &http.Client{Transport: localtransport.RoundTripper(dir, localtransport.Local, nil), Timeout: time.Second}
	return local, tcp, gate
}

type cliAdminTCPFixture struct {
	rt     http.RoundTripper
	origin string
}

func (f cliAdminTCPFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	copy := r.Clone(r.Context())
	copy.URL.Host = strings.TrimPrefix(f.origin, "http://")
	return f.rt.RoundTrip(copy)
}

func cliAdminRequest(t *testing.T, client *http.Client, method, route, secret, token string, want int) {
	t.Helper()
	cliAdminFixtureRequest(t, client, method, route, secret, token, `{"action":"list"}`, false, want)
}

func cliAdminFixtureRequest(
	t *testing.T, client *http.Client, method, route, secret, token, body string, stepUp bool, want int,
) []byte {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, "http://127.0.0.1:4777"+route, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Dibs-Local", secret)
	req.Header.Set(cliadmin.Header, token)
	req.Header.Set(cliadmin.CommandHeader, "dibs host list")
	req.Header.Set(cliadmin.CodeHeader, "QRST")
	if stepUp {
		req.Header.Set(cliadmin.StepUpHeader, "1")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != want {
		t.Fatalf("%s %s returned %s, want %d", method, route, resp.Status, want)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s response body: %v", method, route, err)
	}
	return raw
}

func openFixtureCLIAdmin(t *testing.T, client *http.Client) string {
	t.Helper()
	raw := cliAdminFixtureRequest(t, client, "POST", cliadmin.Path, "fixture-secret", "", `{"action":"list"}`, false, http.StatusOK)
	var grant cliadmin.Grant
	if err := json.Unmarshal(raw, &grant); err != nil || !grant.Mocked || !cliadmin.ValidToken(grant.Token) {
		t.Fatalf("could not open a valid mocked CLI session: %v", err)
	}
	return grant.Token
}

func TestCLIAdminSessionCannotAuthorizeProtectedCommands(t *testing.T) {
	t.Setenv("DIBS_PRESENCE_MOCK", "verified")
	client, tcp, _ := cliAdminFixture(t)
	token := openFixtureCLIAdmin(t, client)
	const desktop = "/api/admin/desktop-approvals"
	step := func(client *http.Client, route, body, bearer string, presence bool, want int) {
		t.Helper()
		cliAdminFixtureRequest(t, client, "POST", route, "fixture-secret", bearer, body, presence, want)
	}
	step(client, desktop, `{"enabled":true}`, token, false, http.StatusOK)
	for _, protected := range []struct{ path, body string }{
		{desktop, `{"enabled":false}`},
		{"/api/admin/role", `{"agent":"fixture-worker","role":"admin"}`},
		{"/api/admin/host-credentials", `{"action":"revoke","host_id":"fixture-host"}`},
	} {
		step(client, protected.path, protected.body, token, false, http.StatusForbidden)
	}
	step(tcp, desktop, `{"enabled":false}`, "", true, http.StatusUnauthorized)
	t.Setenv("DIBS_PRESENCE_MOCK", "declined")
	step(client, desktop, `{"enabled":false}`, "", true, http.StatusUnauthorized)
	t.Setenv("DIBS_PRESENCE_MOCK", "verified")
	step(client, desktop, `{"enabled":false}`, "", true, http.StatusOK)
	// The original session still works for routine commands, but the fresh
	// confirmation did not add any standing authority to it.
	step(client, desktop, `{}`, token, false, http.StatusOK)
	step(client, desktop, `{"enabled":false}`, token, false, http.StatusForbidden)
}
