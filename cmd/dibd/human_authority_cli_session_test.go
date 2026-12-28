// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/cliadmin"
	"github.com/agenxy/dibs/internal/localtransport"
)

// Use the production wrapper over a kernel-authenticated, owned local socket.
// The invalid POST command is intentional: the baseline cannot prompt, and
// protection must refuse before it even validates legacy confirmation input.
func TestHumanAuthorityProtectedCLISessionVerbsPreserveSession(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodHead, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			f := newAuthorityRelayFixture(t, false)
			gate := f.api.gate
			token := strings.Repeat("ab", 32)
			before := cliAdminSession{digest: sha256.Sum256([]byte(token)), until: time.Now().Add(time.Minute)}
			gate.mu.Lock()
			gate.cliAdmin = before
			gate.mu.Unlock()
			client := authorityLocalCLIClient(t, gate)
			req, err := http.NewRequestWithContext(t.Context(), method, "http://127.0.0.1:4777"+cliadmin.Path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("X-Dibs-Local", f.secret)
			req.Header.Set(cliadmin.Header, token)
			response, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = response.Body.Close() }()
			if method == http.MethodHead {
				if response.StatusCode != http.StatusForbidden || response.Header.Get("Content-Type") != "application/json" {
					t.Errorf("protected HEAD did not refuse before session access: %s %s", response.Status, response.Header.Get("Content-Type"))
				}
			} else {
				out := map[string]any{}
				if response.Header.Get("Content-Type") == "application/json" {
					if err := json.NewDecoder(response.Body).Decode(&out); err != nil {
						t.Fatal(err)
					}
				}
				requireRelayAuthorityRefusal(t, response.StatusCode, out)
			}
			gate.mu.Lock()
			after := gate.cliAdmin
			gate.mu.Unlock()
			if after != before {
				t.Error("refused CLI session operation changed its existing verifier or expiry")
			}
		})
	}
}

func authorityLocalCLIClient(t *testing.T, gate *authGate) *http.Client {
	t.Helper()
	dir := qShortDir(t)
	ln, err := localtransport.Listen(dir)
	if err != nil {
		t.Fatal(err)
	}
	ipc := &http.Server{
		Handler: gate.wrap(http.NotFoundHandler()), ConnContext: localtransport.ConnContext,
		ReadHeaderTimeout: time.Second,
	}
	go func() { _ = ipc.Serve(ln) }()
	t.Cleanup(func() { _ = ipc.Close(); _ = ln.Close() })
	transport := localtransport.RoundTripper(dir, localtransport.Local, nil)
	if closer, ok := transport.(interface{ CloseIdleConnections() }); ok {
		t.Cleanup(closer.CloseIdleConnections)
	}
	return &http.Client{Transport: transport, Timeout: 3 * time.Second}
}

func TestHumanAuthorityProtectedCLIStepUpRefusesBeforeBody(t *testing.T) {
	f := newAuthorityRelayFixture(t, false)
	client := authorityLocalCLIClient(t, f.api.gate)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		"http://127.0.0.1:4777/api/admin/desktop-approvals", strings.NewReader("{"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Dibs-Local", f.secret)
	req.Header.Set(cliadmin.StepUpHeader, "1")
	// No valid command/code: even the unfixed baseline cannot show a prompt.
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	requireBootstrapHTTPRefusal(t, response)
}
