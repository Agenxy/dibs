// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/web"
)

func TestHumanAuthorityProtectedPasswordBootstrapCannotMint(t *testing.T) {
	f := newAuthorityRelayFixture(t, false)
	beforeBoot, beforeSessions := bootstrapCounts(f.api.gate)
	status, out := f.call(http.MethodPost, "/bootstrap",
		map[string]string{"X-Dibs-Local": f.secret, "X-Dibs-Admin": "correct horse"}, nil)
	requireRelayAuthorityRefusal(t, status, out)
	if boot, sessions := bootstrapCounts(f.api.gate); boot != beforeBoot || sessions != beforeSessions {
		t.Error("refused password bootstrap minted authority")
	}
	if out["bt"] != nil {
		t.Error("protected response exported an old bootstrap token")
	}
}

func TestHumanAuthorityProtectedBootstrapRedemptionPreservesToken(t *testing.T) {
	f := newAuthorityRelayFixture(t, false)
	// Legacy material is setup data, not independent enrollment or proof.
	bt := f.api.gate.mintBootstrap()
	if bt == "" {
		t.Fatal("fixture did not mint its legacy token")
	}
	beforeBoot, beforeSessions := bootstrapCounts(f.api.gate)
	client := *f.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.url+"/?bt="+bt, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	out := map[string]any{}
	if response.StatusCode == http.StatusForbidden {
		if err := json.NewDecoder(response.Body).Decode(&out); err != nil {
			t.Fatal("refusal is not JSON:", err)
		}
	}
	requireRelayAuthorityRefusal(t, response.StatusCode, out)
	if len(response.Cookies()) != 0 || response.Header.Get("Location") != "" {
		t.Error("refused redemption issued a cookie or authority redirect")
	}
	f.api.gate.mu.Lock()
	_, retained := f.api.gate.boot[bt]
	f.api.gate.mu.Unlock()
	if boot, sessions := bootstrapCounts(f.api.gate); !retained || boot != beforeBoot || sessions != beforeSessions {
		t.Error("refused redemption consumed the token or minted a browser session")
	}
}

func bootstrapCounts(g *authGate) (int, int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.boot), len(g.sessions)
}

func TestHumanAuthorityProtectedPrivateBoardRefusesLegacyProof(t *testing.T) {
	for _, route := range []string{"/", "/events"} {
		for _, proof := range []string{"cookie", "expired-cookie", "password"} {
			t.Run(route+"/"+proof, func(t *testing.T) {
				f := newAuthorityRelayFixture(t, false)
				t.Setenv("DIBS_NOTIFY", "off")
				ui, err := web.New(f.eng)
				if err != nil {
					t.Fatal(err)
				}
				mux := http.NewServeMux()
				ui.Register(mux)
				gate := f.api.gate
				server := httptest.NewServer(gate.wrap(mux))
				t.Cleanup(server.Close)
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+route, nil)
				if err != nil {
					t.Fatal(err)
				}
				const cookie = "protected-private-board-fixture"
				if proof == "password" {
					req.Header.Set("X-Dibs-Local", f.secret)
					req.Header.Set("X-Dibs-Admin", "correct horse")
				} else {
					expires := time.Now().Add(time.Hour)
					if proof == "expired-cookie" {
						expires = time.Now().Add(-time.Hour)
					}
					gate.mu.Lock()
					gate.sessions[cookie] = boardSession{exp: expires, page: "fixture-page-key"}
					gate.mu.Unlock()
					req.AddCookie(&http.Cookie{Name: gate.sessionCookieName(), Value: cookie})
				}
				client := server.Client()
				client.Timeout = 3 * time.Second
				response, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = response.Body.Close() }()
				requireBootstrapHTTPRefusal(t, response)
				if proof != "password" {
					gate.mu.Lock()
					_, retained := gate.sessions[cookie]
					gate.mu.Unlock()
					if !retained {
						t.Error("protected private read inspected and pruned a legacy session")
					}
				}
			})
		}
	}
}

func requireBootstrapHTTPRefusal(t *testing.T, response *http.Response) {
	t.Helper()
	out := map[string]any{}
	if response.Header.Get("Content-Type") == "application/json" {
		if err := json.NewDecoder(response.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
	}
	requireRelayAuthorityRefusal(t, response.StatusCode, out)
}
