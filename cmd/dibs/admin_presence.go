// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/agenxy/dibs/internal/humanauth"
)

// adminAuth attaches the person's credential to one admin request.
type adminAuth func(*http.Request)

// adminCredential is how every `dibs admin` command proves the person is
// there: Touch ID where this machine can check it, the admin password
// otherwise.
//
// The browser board took the sensor first from the start, and the CLI asked
// for a password only. So on a Mac with Touch ID, the one command that grants
// a role refused with "no admin password set" and sent the operator to create
// a password the board itself did not need (2026-12-11, granting admin to the
// architect). The sensor path is the same one `dibs web` uses: a presence
// bootstrap with a code the operator compares, redeemed here for a session
// and its page key, which is exactly what godViewAuthorized accepts for
// /api/admin/. Any failure falls back to the password, as `dibs web` does,
// so this never dead-ends.
func adminCredential() (adminAuth, error) {
	secret, secretErr := localSecret()
	if secretErr == nil && humanauth.Available() && atATerminal() {
		auth, err := presenceAdminAuth(secret)
		if err == nil {
			return auth, nil
		}
		if _, statErr := os.Stat(adminHashPath()); statErr != nil {
			return nil, fmt.Errorf("%v; no admin password is set to fall back on "+
				"(`dibs admin set-password` sets one)", strings.TrimSpace(err.Error()))
		}
		fmt.Fprintf(os.Stderr, "# %v\n# Falling back to the admin password.\n",
			strings.TrimSpace(err.Error()))
	}
	pass, err := promptAdminForGodView()
	if err != nil {
		return nil, err
	}
	return func(r *http.Request) {
		if secretErr == nil {
			r.Header.Set("X-Dibs-Local", secret)
		}
		r.Header.Set("X-Dibs-Admin", pass)
	}, nil
}

// presenceAdminAuth asks for Touch ID and returns the board session it opens.
func presenceAdminAuth(secret string) (adminAuth, error) {
	code, err := presenceCode()
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(os.Stderr, "# Confirming it is you. Approve the sheet showing "+
		"%s, and ONLY that one.\n", code)
	grant, err := mintBoard(secret, "", true, code)
	if err != nil {
		return nil, err
	}
	cookie, key, err := redeemAdminSession(grant.BT)
	if err != nil {
		return nil, err
	}
	return func(r *http.Request) {
		r.Header.Set("X-Dibs-Local", secret)
		r.AddCookie(cookie)
		r.Header.Set("X-Dibs-Board-Key", key)
	}, nil
}

// redeemAdminSession spends a one-time bootstrap token the way a browser
// would, and keeps the session cookie and the page key the redirect carries
// in its fragment.
func redeemAdminSession(bt string) (*http.Cookie, string, error) {
	req, err := http.NewRequest(http.MethodGet, origin()+"/?bt="+url.QueryEscape(bt), nil)
	if err != nil {
		return nil, "", err
	}
	// #nosec G704 -- operator-configured board, authenticated/pinned by daemonClient; no tool argument controls its origin
	resp, err := daemonClient(0).Do(req)
	if err != nil {
		return nil, "", reachErr(err)
	}
	defer func() { _ = resp.Body.Close() }()
	return sessionFromRedeem(resp)
}

// sessionFromRedeem reads the session cookie and page key out of a redeem
// response. Both are required: a session without its page key reaches no
// admin route, so returning it would report a credential that unlocks nothing.
func sessionFromRedeem(resp *http.Response) (*http.Cookie, string, error) {
	if resp.StatusCode != http.StatusSeeOther {
		return nil, "", fmt.Errorf("the board did not redeem the confirmation: %s", resp.Status)
	}
	var session *http.Cookie
	for _, c := range resp.Cookies() {
		if strings.HasPrefix(c.Name, "dibs_session") && c.Value != "" {
			session = c
		}
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		return nil, "", fmt.Errorf("the board's redirect was unreadable: %w", err)
	}
	frag, _ := url.ParseQuery(loc.Fragment)
	key := frag.Get("k")
	if session == nil || key == "" {
		return nil, "", errors.New("the board confirmed it was you but returned no session, " +
			"so nothing was unlocked; check the daemon's log for what it refused")
	}
	return session, key, nil
}
