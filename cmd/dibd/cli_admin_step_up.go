// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"io"
	"net/http"
	"path"
	"strings"

	"github.com/agenxy/dibs/internal/cliadmin"
	"github.com/agenxy/dibs/internal/humanauth"
	"github.com/agenxy/dibs/internal/localtransport"
)

func cliAdminOperation(r *http.Request) bool {
	return strings.HasPrefix(path.Clean(r.URL.Path), "/api/admin/") &&
		(r.Header.Get(cliadmin.Header) != "" || r.Header.Get(cliadmin.StepUpHeader) != "")
}

func (g *authGate) authorizeCLIAdminOperation(w http.ResponseWriter, r *http.Request) bool {
	command, ok := readCLIAdminStepUp(w, r)
	if !ok {
		return false
	}
	if r.Header.Get(cliadmin.StepUpHeader) == "1" {
		return g.confirmCLIAdminStepUp(w, r, command)
	}
	if command != "" {
		http.Error(w, "this command requires a fresh admin confirmation; run "+command+" in your terminal",
			http.StatusForbidden)
		return false
	}
	if !g.cliAdminAccess(r, true, false) {
		http.Error(w, "CLI admin session expired or unavailable; run the command again in your terminal",
			http.StatusUnauthorized)
		return false
	}
	return true
}

func readCLIAdminStepUp(w http.ResponseWriter, r *http.Request) (string, bool) {
	if r.Method != http.MethodPost || !cliadmin.HasStepUpActions(r.URL.Path) {
		return "", true
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, cliadmin.StepUpMaxBody))
	_ = r.Body.Close()
	if err != nil {
		http.Error(w, "could not read the admin command; check its arguments and try again", http.StatusBadRequest)
		return "", false
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	command, err := cliadmin.StepUpCommand(r.URL.Path, body)
	if err != nil {
		http.Error(w, "invalid admin arguments; check the command and try again", http.StatusBadRequest)
		return "", false
	}
	return command, true
}

func (g *authGate) confirmCLIAdminStepUp(w http.ResponseWriter, r *http.Request, command string) bool {
	code := r.Header.Get(cliadmin.CodeHeader)
	if command == "" || !g.headerSecret(r) || !localtransport.IsLocal(r.Context()) ||
		!presenceCodeShape.MatchString(code) {
		http.Error(w, "the admin command needs its own confirmation from the private local profile",
			http.StatusUnauthorized)
		return false
	}
	reason := "authorize this command only, " + command + ". " + presenceCodeLine(code)
	if !checkCLIAdminPresence(w, r, reason) {
		return false
	}
	if humanauth.Mocked() {
		w.Header().Set(cliadmin.MockedPresenceHeader, "1")
	}
	return true
}
