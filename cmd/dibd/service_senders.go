// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/agenxy/dibs/internal/cliadmin"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/serviceauth"
)

func (g *authGate) serveService(next http.Handler, w http.ResponseWriter, r *http.Request) bool {
	keys, present := r.Header[http.CanonicalHeaderKey(serviceauth.Header)]
	if !present {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	// A credential-bearing request never falls through to another authority.
	if mixedServiceAuthority(r) {
		publicError(w, http.StatusForbidden, "E_SERVICE_SCOPE", "service credentials cannot be combined with other authority",
			"send only one service credential over verified HTTPS")
		return true
	}
	if len(keys) != 1 || g.hostCredentials == nil || r.TLS == nil {
		publicError(w, http.StatusUnauthorized, "E_SERVICE_CREDENTIAL", "service authentication requires verified HTTPS",
			"use the HTTPS board profile with one imported service credential")
		return true
	}
	ctx, err := g.hostCredentials.AuthenticateService(r.Context(), keys[0])
	if err != nil {
		publicError(w, http.StatusUnauthorized, "E_SERVICE_CREDENTIAL", "service credential is unknown or revoked",
			"ask an admin to revoke and re-mint this service credential; import the replacement")
		return true
	}
	if r.Method != http.MethodPost || r.URL.Path != "/mcp" || r.URL.RawQuery != "" {
		publicError(w, http.StatusForbidden, "E_SERVICE_SCOPE", "this route is outside service authority",
			"use MCP send type notify to a minted recipient ID")
		return true
	}
	next.ServeHTTP(w, r.WithContext(ctx))
	return true
}

func mixedServiceAuthority(r *http.Request) bool {
	for _, header := range []string{
		hostauth.Header, "Authorization", "X-Dibs-Local", "X-Dibs-Admin",
		"X-Dibs-Board-Key", "Cookie", cliadmin.Header, cliadmin.StepUpHeader,
	} {
		if len(r.Header.Values(header)) > 0 {
			return true
		}
	}
	return false
}

func registerServiceSenderAPI(mux *http.ServeMux, eng *engine.Engine) {
	mux.HandleFunc("POST /api/admin/service-senders", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Action        string   `json:"action"`
			Ref           string   `json:"service"`
			Name          string   `json:"name"`
			Recipients    []string `json:"recipients"`
			MayAlertHuman bool     `json:"may_alert_human"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&input); err != nil {
			publicError(w, http.StatusBadRequest, "E_ARGUMENT", "invalid service sender request",
				"use dibs service add, remint, list or revoke")
			return
		}
		res, err := eng.ServiceSendersByHuman(
			r.Context(), input.Action, input.Ref, input.Name, input.Recipients, input.MayAlertHuman)
		var domain *core.Error
		if errors.As(err, &domain) {
			publicError(w, http.StatusBadRequest, domain.Code, domain.Msg, domain.Hint)
			return
		}
		writeAdminResult(w, res, err)
	})
}
