// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/agenxy/dibs/internal/cliadmin"
	"github.com/agenxy/dibs/internal/core"
)

func TestHumanAuthorityMergedBrowserDispatch(t *testing.T) {
	eng, _, _ := protectedBrowserPrivateFixture(t)
	gate := newAuthGate("fixture-secret", "", "127.0.0.1:4777")
	gate.hostCredentials = eng
	const (
		bootstrap = core.HumanAuthorityOldBearerBootstrap
		write     = core.HumanAuthorityHumanWrite
		admin     = core.HumanAuthorityAdministration
		noAction  = core.HumanAuthorityUnclassified
	)
	type browserCase struct {
		method, path, header string
		action               core.HumanAuthorityAction
	}
	cases := []browserCase{
		{http.MethodGet, "/api/board?bt=fixture-token", "", bootstrap},
		{http.MethodGet, cliadmin.Path, "", bootstrap},
		{http.MethodPost, cliadmin.Path, "", bootstrap},
		{http.MethodDelete, cliadmin.Path, "", bootstrap},
		{http.MethodPost, "/bootstrap", "", bootstrap},
		{http.MethodPost, "/api/admin/role", cliadmin.Header, bootstrap},
		{http.MethodPost, "/api/admin/role", cliadmin.StepUpHeader, bootstrap},
		{http.MethodGet, "/api/logs?bt=fixture-token", "", bootstrap},
		{http.MethodGet, "/", "", write},
		{http.MethodHead, "/", "", write},
		{http.MethodGet, "/events", "", write},
		{http.MethodHead, "/events", "", write},
		{http.MethodGet, "/api/admin/agent-credentials", "", admin},
		{http.MethodHead, "/api/admin/agent-credentials", "", admin},
		{http.MethodPost, "/api/admin/role", "", admin},
		{http.MethodPost, "/api/admin/relocate", "", admin},
		{http.MethodPost, "/api/admin/permission", "", admin},
		{http.MethodPost, "/api/admin/prune", "", admin},
		{http.MethodPost, "/api/admin/service-senders", "", admin},
		{http.MethodPost, "/api/admin/links", "", admin},
		{http.MethodPost, "/api/admin/desktop-approvals", "", admin},
		{http.MethodPost, "/api/admin/host-credentials", "", core.HumanAuthorityHostCredential},
		{http.MethodPost, "/api/admin/invites", "", core.HumanAuthorityInvitation},
		{http.MethodPost, "/api/folder-access/request", "", write},
		{http.MethodPost, "/api/../api/admin//role", "", admin},
		{http.MethodGet, "/api/board", "", noAction},
		{http.MethodGet, "/api/admin/role", "", noAction},
		{http.MethodPost, "/api/admin/agent-credentials", "", noAction},
		{http.MethodGet, "/bootstrap", "", noAction},
	}
	for _, method := range []string{
		http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodOptions, http.MethodConnect, http.MethodTrace,
	} {
		cases = append(cases, browserCase{method, "/api/logs", "", admin})
	}
	for _, tc := range cases {
		t.Run(tc.method+":"+tc.path+":"+tc.header, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.header != "" {
				req.Header.Set(tc.header, "1")
			}
			wantGate := tc.action != noAction
			if action, needed := browserAuthorityAction(req); action != tc.action || needed != wantGate {
				t.Errorf("authority choice = (%v, %t), want (%v, %t)", action, needed, tc.action, wantGate)
			}
			res := httptest.NewRecorder()
			allowed := gate.admitBrowserAuthority(res, req)
			if !wantGate {
				if !allowed || res.Body.Len() != 0 {
					t.Error("request was unexpectedly handled by the browser authority gate")
				}
				return
			}
			var refusal struct{ Code, Hint string }
			if allowed || res.Code != http.StatusForbidden || res.Header().Get("Cache-Control") != "no-store" ||
				json.Unmarshal(res.Body.Bytes(), &refusal) != nil ||
				refusal.Code != "E_HUMAN_AUTHORITY" || refusal.Hint == "" {
				t.Errorf("expected noncacheable typed authority refusal, got HTTP %d, code %q", res.Code, refusal.Code)
			}
		})
	}
}
