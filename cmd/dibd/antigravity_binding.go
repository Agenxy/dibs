// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"net/http"

	"github.com/agenxy/dibs/internal/engine"
)

func registerJoinedAntigravityBinding(mux *http.ServeMux, eng *engine.Engine) {
	const path = engine.JoinedAntigravityBindingPath
	mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		targets, err := eng.JoinedAntigravityTargets(r.Context())
		if err != nil {
			refuse(w, http.StatusForbidden, "Antigravity binding requires this enrolled host's attached bridge")
			return
		}
		_ = json.NewEncoder(w).Encode(targets)
	})
	mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		var target engine.JoinedAntigravityTarget
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&target) != nil {
			refuse(w, http.StatusBadRequest, "send the current Antigravity target returned by this host's binding route")
			return
		}
		changed, err := eng.ConfirmJoinedAntigravity(r.Context(), target)
		if err != nil {
			refuse(w, http.StatusForbidden, "Antigravity binding requires this enrolled host's current agent and bridge")
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"changed": changed})
	})
}
