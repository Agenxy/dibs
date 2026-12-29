// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/web"
)

func TestRecoveryCacheStatusCountsArchivedAsOpenThroughLocalAPI(t *testing.T) {
	dir := cliIPCProfile(t)
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	led, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"), "fixture-status-board", box)
	if err != nil {
		t.Fatal(err)
	}
	state := core.NewState("fixture-status-board", core.DefaultLimits())
	for id, status := range map[string]core.AgentStatus{"active": core.StatusActive, "archived": core.StatusArchived, "closed": core.StatusClosed} {
		state.Agents[id] = &core.Agent{ID: id, Name: "fixture-status", Status: status, LastCoordination: time.Now()}
	}
	e := engine.New(state, led, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		<-done
		if err := led.Close(); err != nil {
			t.Error(err)
		}
	})
	surface, err := web.New(e)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	surface.Register(mux)
	server := newLocalTestServer(t, dir, mux)
	client := &http.Client{Transport: localtransport.RoundTripper(dir, localtransport.Local, nil), Timeout: 2 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	response, err := client.Get(server.URL + "/api/recovery-cache-status?name=fixture-status")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var status recoveryBoardStatus
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK || json.Unmarshal(body, &status) != nil {
		t.Fatal("actual local status API did not provide a count reply")
	}
	// An observer route may show only this count projection. A new field needs
	// a new authority decision, not a silent addition.
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	want := []string{"closed_seats", "name", "node", "older_bridges", "open_seats"}
	if got := slices.Sorted(maps.Keys(fields)); !slices.Equal(got, want) {
		t.Errorf("status reply fields = %v, want only %v", got, want)
	}
	if status.OpenSeats == nil || *status.OpenSeats != 2 || status.ClosedSeats == nil || *status.ClosedSeats != 1 {
		t.Error("archived resumable seat was mistaken for a closed seat through the production API")
	}
	remote, err := server.Client().Get(server.URL + "/api/recovery-cache-status?name=fixture-status")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = remote.Body.Close() }()
	if remote.StatusCode != http.StatusForbidden {
		t.Error("local-file status query accepted unattested TCP instead of private IPC")
	}
}

// Use the real web/engine status door beside the existing real MCP server.
// Only tests that explicitly enable it gain the additional read-only route.
func enableRecoveryCacheStatus(t *testing.T, f *recoveryStdio) {
	t.Helper()
	surface, err := web.New(f.eng)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	surface.Register(mux)
	var handler http.Handler = mux
	f.cacheStatusAPI.Store(&handler)
}
