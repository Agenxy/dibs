// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/agenxy/dibs/internal/engine"
)

// registerWakeAPI is the other half of a wake on another machine: the host's
// bridge reports how the command it ran came out, and lists what is attached.
//
//	POST /api/wake-result   {id, host, ok, detail}   → {accepted}
//	GET  /api/hosts                                  → {hosts: [{host, harnesses, since}], self: [id…]}
//
// Both use the credential that opened the bridge's stream.
// A report names a request id the hub handed out and
// is accepted once; a report for a request nobody is waiting on is refused so
// a bridge that lost track learns it rather than believing it was heard.
func registerWakeAPI(mux *http.ServeMux, eng *engine.Engine, secret string) {
	authed := func(r *http.Request) bool {
		return wakeAPIAuthorized(r, secret)
	}
	registerNativeWakeFence(mux, eng, authed)
	registerJoinedAntigravityBinding(mux, eng)
	mux.HandleFunc("POST /api/wake-result", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if !authed(r) {
			refuse(w, http.StatusUnauthorized, "a wake result needs the board's secret")
			return
		}
		var res engine.WakeResult
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&res); err != nil {
			refuse(w, http.StatusBadRequest, "the wake result did not parse: "+err.Error())
			return
		}
		if res.ID == 0 || res.Host == "" {
			refuse(w, http.StatusBadRequest, "a wake result names the request id and the host that ran it")
			return
		}
		if !wakeHostMatches(r, res.Host) {
			refuse(w, http.StatusForbidden, "report only a wake addressed to your enrolled host")
			return
		}
		if !submitWakeResult(r, eng, res) {
			refuse(w, http.StatusNotFound, "no wake is waiting on that report: the hub gave up on it, "+
				"or the id is not one it handed out")
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"accepted": true})
	})
	mux.HandleFunc("GET /api/hosts", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if !authed(r) {
			refuse(w, http.StatusUnauthorized, "listing attached hosts needs the board's secret")
			return
		}
		_ = json.NewEncoder(w).Encode(wakeHostInventory(r, eng))
	})
}

func wakeAPIAuthorized(r *http.Request, secret string) bool {
	if _, ok := engine.HostPrincipalFrom(r.Context()); ok {
		return true
	}
	if secret == "" {
		return false
	}
	if h := r.Header.Get("X-Dibs-Local"); h != "" && subtle.ConstantTimeCompare([]byte(h), []byte(secret)) == 1 {
		return true
	}
	scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	return found && strings.EqualFold(scheme, "Bearer") && subtle.ConstantTimeCompare([]byte(token), []byte(secret)) == 1
}

func wakeHostInventory(r *http.Request, eng *engine.Engine) map[string]any {
	hosts := eng.HostBridges()
	if principal, ok := engine.HostPrincipalFrom(r.Context()); ok {
		own := make([]engine.HostBridgeInfo, 0, 1)
		for _, h := range hosts {
			if h.Host == principal.HostID {
				own = append(own, h)
			}
		}
		return map[string]any{"hosts": own}
	}
	if hosts == nil {
		hosts = []engine.HostBridgeInfo{}
	}
	// Doctor uses the same set of local host IDs, including aliases, as the waker.
	return map[string]any{"hosts": hosts, "self": eng.SelfHostIDs()}
}

func wakeHostMatches(r *http.Request, reported string) bool {
	principal, scoped := engine.HostPrincipalFrom(r.Context())
	return !scoped || principal.HostID == reported
}

func submitWakeResult(r *http.Request, eng *engine.Engine, result engine.WakeResult) bool {
	if _, scoped := engine.HostPrincipalFrom(r.Context()); scoped {
		return eng.ReportJoinedHostWakeResult(r.Context(), result)
	}
	return eng.ReportWakeResult(result)
}
