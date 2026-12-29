// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package web

import (
	"net/http"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/localtransport"
)

// This count-only query serves the administrator's local-file transaction.
// It neither grants mutation authority nor takes/reads a credential-cache lock.
func (s *Server) apiRecoveryCacheStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !localtransport.IsLocal(r.Context()) {
		http.Error(w, "recovery-cache status requires owner-authenticated local IPC", http.StatusForbidden)
		return
	}
	name := r.URL.Query().Get("name")
	if len(name) > core.DefaultLimits().MaxNameBytes {
		http.Error(w, "registered name is too long", http.StatusBadRequest)
		return
	}
	result, err := s.eng.RecoveryCacheStatus(r.Context(), name)
	writeJSON(w, result, err)
}
