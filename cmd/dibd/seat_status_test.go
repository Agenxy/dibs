// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
)

func TestSeatStatusSurvivesRealDaemonRestart(t *testing.T) {
	dir := qShortDir(t)
	addr, stop := qStartBoard(t, dir)
	client := &http.Client{Transport: localtransport.RoundTripper(dir, localtransport.Local, nil), Timeout: 5 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		return backupFixtureTool(t, t.Context(), client, "http://"+addr, name, args)
	}
	seat := call("register", map[string]any{"name": "restart-seat", "session_id": "restart-fixture-session"})
	observer := call("register", map[string]any{"name": "restart-observer"})["token"]
	if seat["nonce"] == nil || seat["token"] == nil || seat["agent_id"] == nil || observer == nil {
		t.Fatal("fixture did not create the seats")
	}
	query := map[string]any{"token": observer, "agent": seat["agent_id"]}
	if got := call("seat_status", query); got["session_route"] != "open" {
		t.Fatalf("incorrect initial session route: %v", got)
	}
	call("check_in", map[string]any{"token": seat["token"]})
	call("update", map[string]any{"token": seat["token"], "close_session_route": true})
	before := call("seat_status", query)
	if before["session_route"] != "closed" || before["last_opened_by"] != "register" ||
		before["generation"] != float64(1) || before["last_opened_serial"] != seat["serial"] {
		t.Fatalf("incorrect recorded seat before restart: %v", before)
	}
	stop()
	client.CloseIdleConnections()
	addr, _ = qStartBoard(t, dir)
	if after := call("seat_status", query); !maps.Equal(before, after) {
		t.Fatalf("real daemon restart changed the seat record: %v → %v", before, after)
	}
}
