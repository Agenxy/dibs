// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/hostauth"
)

func (g *authGate) serveJoinedHost(next http.Handler, w http.ResponseWriter, r *http.Request) bool {
	keys := r.Header.Values(hostauth.Header)
	if len(keys) == 0 {
		return false
	}
	if len(keys) != 1 || g.hostCredentials == nil || r.TLS == nil {
		publicError(w, http.StatusUnauthorized, "E_HOST_CREDENTIAL", "joined-host authentication requires verified HTTPS",
			"use the HTTPS join profile and import one current credential")
		return true
	}
	ctx, release, err := g.hostCredentials.AuthenticateHost(r.Context(), keys[0])
	if err != nil {
		publicError(w, http.StatusUnauthorized, "E_HOST_CREDENTIAL", "host credential is unknown or revoked",
			"ask the hub admin to check dibs host list and import a current credential")
		return true
	}
	defer release()
	// Do not fall through to local auth, including when the sender also
	// supplies a cookie or a local credential.
	if joinedHostRouteAllowed(r.Method + " " + r.URL.Path) {
		next.ServeHTTP(w, r.WithContext(ctx))
	} else {
		publicError(w, http.StatusForbidden, "E_HOST_SCOPE", "this route is outside joined-host authority",
			"use agent-scoped MCP tools; ask the hub operator for local or admin actions")
	}
	return true
}

var joinedHostRoutes = [...]string{
	"POST /mcp", "POST /api/wake-result", "POST /api/wake-owed", "GET /api/hosts", "GET " + hostauth.IdentityPath,
}

func joinedHostRouteAllowed(pattern string) bool {
	for _, route := range joinedHostRoutes {
		if route == pattern {
			return true
		}
	}
	_, ok := joinedHumanRoutes[pattern]
	return ok
}

func registerHostIdentityAPI(mux *http.ServeMux, nodeID string) {
	mux.HandleFunc("GET "+hostauth.IdentityPath, func(w http.ResponseWriter, r *http.Request) {
		host, ok := engine.HostPrincipalFrom(r.Context())
		if !ok {
			publicError(w, http.StatusUnauthorized, "E_HOST_CREDENTIAL", "host identity requires a joined-host credential",
				"connect over verified HTTPS using a current host credential")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(hostauth.Identity{HostID: host.HostID, NodeID: nodeID})
	})
}

func registerHostCredentialAPI(mux *http.ServeMux, eng *engine.Engine) {
	mux.HandleFunc("POST /api/admin/host-credentials", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Action string `json:"action"`
			HostID string `json:"host_id"`
			Label  string `json:"label"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&input); err != nil {
			publicError(w, http.StatusBadRequest, "E_ARGUMENT", "invalid host credential request",
				"use dibs host add, list or revoke")
			return
		}
		res, err := eng.HostCredentialByHuman(r.Context(), input.Action, input.HostID, input.Label)
		var domain *core.Error
		if errors.As(err, &domain) {
			publicError(w, http.StatusBadRequest, domain.Code, domain.Msg, domain.Hint)
			return
		}
		writeAdminResult(w, res, err)
	})
}
