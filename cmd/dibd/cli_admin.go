// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/agenxy/dibs/internal/cliadmin"
	"github.com/agenxy/dibs/internal/humanauth"
	"github.com/agenxy/dibs/internal/localtransport"
)

const cliAdminIdle = 10 * time.Minute

// One active CLI session per board. Store its verifier in memory so a restart
// revokes it and an expired capability cannot be revived by a copied file.
type cliAdminSession struct {
	digest [sha256.Size]byte
	until  time.Time
}

func (g *authGate) cliAdminAccess(r *http.Request, use, revoke bool) bool {
	token := r.Header.Get(cliadmin.Header)
	if !cliadmin.ValidToken(token) || !localtransport.IsLocal(r.Context()) || !g.headerSecret(r) {
		return false
	}
	digest := sha256.Sum256([]byte(token))
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	if !now.Before(g.cliAdmin.until) || subtle.ConstantTimeCompare(digest[:], g.cliAdmin.digest[:]) != 1 {
		return false
	}
	switch {
	case revoke:
		g.cliAdmin = cliAdminSession{}
	case use:
		g.cliAdmin.until = now.Add(cliAdminIdle)
	}
	return true
}

func (g *authGate) serveCLIAdminSession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !localtransport.IsLocal(r.Context()) || !g.headerSecret(r) {
		http.Error(w, "CLI admin sessions require the board's private local profile", http.StatusUnauthorized)
		return
	}
	switch r.Method {
	case http.MethodHead:
		if !g.cliAdminAccess(r, false, false) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case http.MethodDelete:
		g.cliAdminAccess(r, false, true)
		w.WriteHeader(http.StatusNoContent)
	case http.MethodPost:
		g.openCLIAdminSession(w, r)
	default:
		w.Header().Set("Allow", "POST, HEAD, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (g *authGate) openCLIAdminSession(w http.ResponseWriter, r *http.Request) {
	command := r.Header.Get(cliadmin.CommandHeader)
	code := r.Header.Get(cliadmin.CodeHeader)
	if !cliadmin.ValidCommand(command) || !presenceCodeShape.MatchString(code) {
		http.Error(w, "invalid CLI confirmation command or code; run the admin command again in your terminal",
			http.StatusBadRequest)
		return
	}
	reason := "open a CLI admin session requested by " + command +
		". It permits further admin commands until ten minutes of inactivity. " + presenceCodeLine(code)
	if !checkCLIAdminPresence(w, r, reason) {
		return
	}
	token := randomSessionToken()
	if token == "" {
		http.Error(w, "could not generate a CLI admin credential; check and retry on this machine",
			http.StatusInternalServerError)
		return
	}
	g.mu.Lock()
	g.cliAdmin = cliAdminSession{digest: sha256.Sum256([]byte(token)), until: time.Now().Add(cliAdminIdle)}
	g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(cliadmin.Grant{Token: token, Mocked: humanauth.Mocked()})
}

func checkCLIAdminPresence(w http.ResponseWriter, r *http.Request, reason string) bool {
	verdict, err := humanauth.Check(r.Context(), reason)
	if err != nil && verdict != humanauth.Unavailable {
		msg := "CLI admin confirmation failed; run the command in your terminal again"
		if errors.Is(err, humanauth.ErrPromptBusy) {
			msg = "another confirmation is waiting; decline it if you did not start it, then try again"
		}
		http.Error(w, msg, statusForPresenceErr(err))
		return false
	}
	if verdict != humanauth.Verified {
		cliAdminPresenceRefusal(w, verdict)
		return false
	}
	if r.Context().Err() != nil {
		http.Error(w, "the CLI admin request expired; run the command again", http.StatusRequestTimeout)
		return false
	}
	return true
}

func cliAdminPresenceRefusal(w http.ResponseWriter, verdict humanauth.Verdict) {
	switch verdict {
	case humanauth.Unavailable:
		http.Error(w, "this board cannot check presence; use the configured admin password in your terminal",
			http.StatusPreconditionFailed)
	case humanauth.Abandoned:
		http.Error(w, "CLI admin confirmation expired; run the command again in your terminal", http.StatusRequestTimeout)
	default:
		http.Error(w, "CLI admin confirmation was declined; run the command again if you want to authorize it",
			http.StatusUnauthorized)
	}
}
