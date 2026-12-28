// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/invites"
	"github.com/agenxy/dibs/internal/web"
)

func TestHumanAuthorityProtectedRemainingAdminHTTPPrework(t *testing.T) {
	f := newAuthorityRelayFixture(t, false)
	gate := newAuthGate(f.secret, filepath.Join(f.dir, "admin.hash"), "127.0.0.1:4777")
	gate.hostCredentials = f.eng
	mux := http.NewServeMux()
	ui, err := web.New(f.eng)
	if err != nil {
		t.Fatal(err)
	}
	ui.Register(mux)
	registerAdminAPI(mux, f.eng)
	registerInvitationAPI(mux, &invites.Service{Engine: f.eng, Store: invites.Store{Dir: t.TempDir()}})
	links, err := newLinkService(f.eng, boardconfig.LinkConfig{}, f.dir)
	if err != nil {
		t.Fatal(err)
	}
	mux.HandleFunc("POST /api/admin/links", links.admin)
	handler := gate.wrap(mux)

	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/admin/permission"},
		{http.MethodPost, "/api/admin/prune"},
		{http.MethodPost, "/api/admin/service-senders"},
		{http.MethodPost, "/api/admin/invites"},
		{http.MethodPost, "/api/admin/links"},
		{http.MethodPost, "/api/admin/desktop-approvals"},
		{http.MethodGet, "/api/admin/agent-credentials"},
		{http.MethodHead, "/api/admin/agent-credentials"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			body := &authorityBodyProbe{Reader: strings.NewReader("invalid JSON")}
			if tc.method == http.MethodPost {
				req.Body = io.NopCloser(body)
			}
			req.Header.Set("X-Dibs-Local", f.secret)
			req.Header.Set("X-Dibs-Admin", "correct horse")
			const expired = "admin-invites-expired-fixture"
			gate.sessions[expired] = boardSession{exp: time.Now().Add(-time.Hour)}
			req.AddCookie(&http.Cookie{Name: gate.sessionCookieName(), Value: expired})
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)

			if res.Code != http.StatusForbidden || res.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("want noncacheable authority refusal, got HTTP %d", res.Code)
			}
			if tc.method != http.MethodHead {
				var refusal struct{ Code, Hint string }
				if err := json.Unmarshal(res.Body.Bytes(), &refusal); err != nil ||
					refusal.Code != "E_HUMAN_AUTHORITY" || refusal.Hint == "" {
					t.Errorf("authority refusal or corrective hint missing, got code %q", refusal.Code)
				}
			}
			if body.reads != 0 {
				t.Errorf("protected admin request body read %d times", body.reads)
			}
			if _, ok := gate.sessions[expired]; !ok {
				t.Error("protected admin request consulted legacy session proof")
			}
		})
	}
}

func TestHumanAuthorityProtectedCredentialInventorySharedHandler(t *testing.T) {
	f := newAuthorityRelayFixture(t, false)
	mux := http.NewServeMux()
	ui, err := web.New(f.eng)
	if err != nil {
		t.Fatal(err)
	}
	ui.Register(mux)
	for _, path := range []string{"/api/agent-credentials", "/api/admin/agent-credentials"} {
		t.Run(path, func(t *testing.T) {
			res := httptest.NewRecorder()
			mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
			var refusal struct{ Code, Hint string }
			if err := json.Unmarshal(res.Body.Bytes(), &refusal); err != nil ||
				res.Code != http.StatusForbidden || refusal.Code != "E_HUMAN_AUTHORITY" ||
				refusal.Hint == "" || res.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("shared inventory handler did not return the authority refusal, HTTP %d code %q", res.Code, refusal.Code)
			}
		})
	}
}

func TestHumanAuthorityInvitationStorePrework(t *testing.T) {
	f := newAuthorityRelayFixture(t, false)
	ctx := t.Context()
	_, legacy, err := f.eng.HumanAgent(ctx)
	if err != nil || legacy == "" {
		t.Fatal("fixture did not recover a legacy human bearer:", err)
	}
	for _, actor := range []string{"human", "saved bearer"} {
		t.Run(actor, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "unopened-invites")
			var exportCalls int
			service := &invites.Service{
				Engine: f.eng, Store: invites.Store{Dir: dir}, URL: "https://guest.example.invalid",
				RecoveryNonce: func(string) (string, error) {
					exportCalls++
					return strings.Repeat("a", 64), nil
				},
			}
			var result core.Result
			var err error
			if actor == "human" {
				result, err = service.Human(ctx, "mint", "fixture-child", "", 3600, true)
			} else {
				result, err = service.Handle(ctx, legacy, "mint", "", "", 3600, true)
			}
			var refusal *core.Error
			if !errors.As(err, &refusal) || refusal.Code != "E_HUMAN_AUTHORITY" || refusal.Hint == "" || result != nil {
				t.Errorf("want typed authority refusal before invitation export, got %v", err)
			}
			if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) || exportCalls != 0 {
				t.Errorf("refused invitation touched the store or recovery exporter, stat=%v calls=%d", err, exportCalls)
			}
		})
	}

	issuer, err := f.eng.Do(ctx, &core.Op{
		Kind: core.OpRegister, Name: "fixture-local-issuer", Nonce: "fixture-local-issuer-nonce",
	})
	if err != nil || issuer["token"] == nil {
		t.Fatal("fixture did not register an ordinary agent:", err)
	}
	service := &invites.Service{
		Engine: f.eng, Store: invites.Store{Dir: t.TempDir()}, URL: "https://guest.example.invalid",
		Policy: boardconfig.InvitesConfig{Who: "any"},
	}
	result, err := service.Handle(ctx, issuer["token"].(string), "mint", "", "", 3600, false)
	if err != nil || result["issued_by"] != issuer["agent_id"] || result["key"] == nil {
		t.Fatal("protected human authority changed ordinary coordination issuance:", err)
	}

	normal := engine.New(core.NewState("fixture-off", core.DefaultLimits()), nil, nil)
	service = &invites.Service{Engine: normal, Store: invites.Store{Dir: t.TempDir()}}
	if result, err := service.Human(ctx, "list", "", "", 0, false); err != nil || result["invites"] == nil {
		t.Fatal("normal human invitation listing changed:", err)
	}
}
