// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/cliadmin"
	"github.com/agenxy/dibs/internal/folderaccess"
)

type authorityBodyProbe struct {
	*strings.Reader
	reads int
}

func (b *authorityBodyProbe) Read(p []byte) (int, error) {
	b.reads++
	return b.Reader.Read(p)
}

func TestHumanAuthorityProtectedBrowserAdminPrework(t *testing.T) {
	f := newAuthorityRelayFixture(t, false)
	gate := newAuthGate(f.secret, filepath.Join(f.dir, "admin.hash"), "127.0.0.1:4777")
	gate.hostCredentials = f.eng
	folders := folderaccess.New(t.TempDir(), func(string) error { return nil })
	mux := http.NewServeMux()
	registerAdminAPI(mux, f.eng)
	registerFolderAccessAPI(mux, folders)
	handler := gate.wrap(mux)

	for _, tc := range []struct {
		name, path string
		admin      bool
		cli        bool
	}{
		{name: "role", path: "/api/admin/role", admin: true},
		{name: "relocate", path: "/api/admin/relocate", admin: true},
		{name: "host credentials", path: "/api/admin/host-credentials", admin: true},
		{name: "CLI step-up", path: "/api/admin/relocate", admin: true, cli: true},
		{name: "folder access", path: "/api/folder-access/request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &authorityBodyProbe{Reader: strings.NewReader("invalid JSON")}
			req := httptest.NewRequest(http.MethodPost, tc.path, body)
			req.Header.Set("X-Dibs-Local", f.secret)
			const expired = "expired-fixture-session"
			if tc.admin {
				req.Header.Set("X-Dibs-Admin", "correct horse")
				// A normal browser admin proof would retire this expired
				// cookie before checking the valid password below it.
				gate.sessions[expired] = boardSession{exp: time.Now().Add(-time.Hour)}
				req.AddCookie(&http.Cookie{Name: gate.sessionCookieName(), Value: expired})
			}
			if tc.cli {
				req.Header.Set(cliadmin.StepUpHeader, "1")
			}
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)

			var refusal struct{ Code, Hint string }
			if err := json.Unmarshal(res.Body.Bytes(), &refusal); err != nil ||
				res.Code != http.StatusForbidden || refusal.Code != "E_HUMAN_AUTHORITY" ||
				refusal.Hint == "" || res.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("want typed, noncacheable authority refusal, got HTTP %d: %s", res.Code, res.Body)
			}
			if body.reads != 0 {
				t.Errorf("protected request body read %d times", body.reads)
			}
			if _, ok := gate.sessions[expired]; tc.admin && !ok {
				t.Error("legacy admin proof consulted the browser session")
			}
			if got := folders.Snapshot(); len(got) != 0 {
				t.Errorf("protected request started folder acquisition: %v", got)
			}
		})
	}
}
