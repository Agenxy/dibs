// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func redeemResponse(t *testing.T, status int, cookie, location string) *http.Response {
	t.Helper()
	rec := httptest.NewRecorder()
	if cookie != "" {
		http.SetCookie(rec, &http.Cookie{Name: "dibs_session_4777", Value: cookie, Path: "/"})
	}
	if location != "" {
		rec.Header().Set("Location", location)
	}
	rec.WriteHeader(status)
	resp := rec.Result()
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// A Touch ID confirmation is only a credential when the redeem hands back BOTH
// the session and its page key: the gate accepts neither alone for
// /api/admin/, so returning half of it would report a grant that unlocks
// nothing.
func TestAdminSessionNeedsCookieAndPageKey(t *testing.T) {
	c, key, err := sessionFromRedeem(redeemResponse(t, http.StatusSeeOther, "sess", "/#k=page")) //nolint:bodyclose // closed by t.Cleanup in redeemResponse
	if err != nil || c.Value != "sess" || key != "page" {
		t.Fatalf("full redeem: got %v %q %v", c, key, err)
	}
	//nolint:bodyclose // each is closed by t.Cleanup in redeemResponse
	for name, resp := range map[string]*http.Response{
		"no page key":   redeemResponse(t, http.StatusSeeOther, "sess", "/"),
		"no cookie":     redeemResponse(t, http.StatusSeeOther, "", "/#k=page"),
		"not redeemed":  redeemResponse(t, http.StatusOK, "sess", "/#k=page"),
		"refused token": redeemResponse(t, http.StatusUnauthorized, "", ""),
	} {
		if _, _, err := sessionFromRedeem(resp); err == nil {
			t.Errorf("%s: accepted as a credential", name)
		}
	}
}

func TestRoleGrantReadsAsEnglish(t *testing.T) {
	for role, want := range map[string]string{"admin": "an", "coordinator": "a", "member": "a"} {
		if got := article(role); got != want {
			t.Errorf("article(%q) = %q, want %q", role, got, want)
		}
	}
}
