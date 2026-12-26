// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/agenxy/dibs/internal/incidentfloor"
)

// The built-daemon CLI test proves main's wiring. This smaller fixture
// isolates the auth/public-route boundary and preserves authenticated MCP.
func TestIncidentHeaderStaysInsideCoordinationAuth(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, protected := range []bool{false, true} {
		mode := "legacy"
		if protected {
			mode = "protected"
		}
		t.Run(mode, func(t *testing.T) {
			gate := newAuthGate("fixture-secret", filepath.Join(t.TempDir(), "admin.hash"), "127.0.0.1:4777")
			handler := gate.wrap(reportIncidentProtection(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}), filepath.Join(t.TempDir(), "board"), protected))
			for _, tc := range []struct {
				path, secret string
				badOrigin    bool
				want         string
			}{
				{"/api/board", "fixture-secret", false, mode},
				{"/mcp", "fixture-secret", false, mode},
				{"/api/board", "", false, ""},
				{"/mcp", "", false, ""},
				{"/api/board", "wrong-secret", false, ""},
				{"/livez", "", false, ""},
				{"/livez", "fixture-secret", false, ""},
				{"/x/../livez", "", false, ""},
				{"/api/board", "fixture-secret", true, ""},
			} {
				req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:4777"+tc.path, nil)
				req.Header.Set("X-Dibs-Local", tc.secret)
				if tc.badOrigin {
					req.Header.Set("Origin", "https://foreign.invalid")
				}
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, req)
				if got := response.Header().Get(incidentfloor.ModeHeader); got != tc.want {
					t.Errorf("%s authenticated=%t badOrigin=%t mode=%q want=%q",
						tc.path, tc.secret == "fixture-secret", tc.badOrigin, got, tc.want)
				}
				wantCustody := ""
				if tc.want == "protected" {
					wantCustody = "unknown"
				}
				if got := response.Header().Get(incidentfloor.CustodyHeader); got != wantCustody {
					t.Errorf("%s authenticated=%t badOrigin=%t custody=%q want=%q",
						tc.path, tc.secret == "fixture-secret", tc.badOrigin, got, wantCustody)
				}
				if tc.want != "" && response.Code != http.StatusOK {
					t.Errorf("authenticated %s was not served: %d", tc.path, response.Code)
				}
			}
		})
	}
}
