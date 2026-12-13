// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/mcp"
	"github.com/agenxy/dibs/internal/testcodexipc"
	"github.com/agenxy/dibs/internal/wakeexec"
)

func TestJoinedCodexWakeThroughStream(t *testing.T) {
	for _, mode := range []string{"idle", "no-owner"} {
		t.Run(mode, func(t *testing.T) { testJoinedCodexWakeThroughStream(t, mode) })
	}
}

func testJoinedCodexWakeThroughStream(t *testing.T, mode string) {
	const host = "joined-workstation"
	app := testcodexipc.Start(t, mode, nil)
	t.Setenv("DIBS_DIR", cliIPCProfile(t))
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	eng := archivedCodexWakeEngine(t, host)
	credential, err := eng.HostCredentialByHuman(ctx, "add", host, "Joined Codex fixture")
	if err != nil {
		t.Fatal(err)
	}
	sender, err := eng.Do(ctx, &core.Op{Kind: core.OpRegister, Name: "sender"})
	if err != nil {
		t.Fatal(err)
	}

	reports := make(chan engine.WakeResult, 1)
	hub := joinedCodexWakeHub(eng, reports)
	defer hub.Close()
	b := newWakeBridge(hub.URL, credential["credential"].(string), host, map[string]boardconfig.WakeExec{
		"codex": {Argv: []string{"codex", "queue", "--thread", "{thread}", "--message", "{message}"}},
	})
	b.client, b.streams = hub.Client(), hub.Client()
	var fallback, opened atomic.Int32
	b.run = func(_, _ []string, _, _ string, _, _ time.Duration) wakeexec.CommandOutcome {
		fallback.Add(1)
		return wakeexec.CommandOutcome{OK: true}
	}
	b.show = harnessenv.Shower{Open: func([]string) error { opened.Add(1); return nil }}
	streamCtx, stop := context.WithCancel(ctx)
	stream := make(chan error, 1)
	go func() {
		defer close(stream)
		stream <- b.attachOnce(streamCtx)
	}()
	defer func() {
		stop()
		if err := <-stream; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("closing the joined wake stream: %v", err)
		}
	}()
	for len(eng.HostBridges()) == 0 {
		select {
		case err := <-stream:
			t.Fatalf("could not attach joined wake stream: %v", err)
		case <-ctx.Done():
			t.Fatal("joined wake stream did not attach")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if _, err := eng.Do(ctx, &core.Op{
		Kind: core.OpSendMessage, Token: sender["token"].(string), To: "joined-worker",
		MsgType: core.MsgNotify, Body: "mail body stays on the board",
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case report := <-reports:
		inputs := len(app.Inputs())
		if fallback.Load() != 0 || opened.Load() != 0 {
			t.Errorf("archived wake reached an opening path: commands=%d opens=%d", fallback.Load(), opened.Load())
		}
		if mode == "idle" && (inputs != 1 || report.NativeDelivery != "accepted" || !report.OK) {
			t.Errorf("wake did not reach its Codex app surface: native inputs=%d, report=%+v", inputs, report)
		}
		if mode == "no-owner" && (inputs != 0 || report.NativeDelivery != "unloaded" || report.OK || !report.NoRetry) {
			t.Errorf("wake without a loaded thread escaped native-only delivery: native inputs=%d, report=%+v", inputs, report)
		}
	case <-ctx.Done():
		t.Fatal("joined wake stream attached but the bridge did not report delivery")
	}
}

func archivedCodexWakeEngine(t *testing.T, host string) *engine.Engine {
	t.Helper()
	state := core.NewState("hub", core.DefaultLimits())
	now := time.Now()
	stale := now.Add(-state.Limits.StaleGrace - time.Minute)
	apply := func(op *core.Op, at time.Time) {
		t.Helper()
		if _, _, err := state.Apply(op, at); err != nil {
			t.Fatal(err)
		}
	}
	apply(&core.Op{
		Kind: core.OpRegister, Name: "joined-worker", NewToken: "fixture-worker", SessionID: testcodexipc.Thread,
		Agent: &core.AgentInfo{Harness: "Codex", HostID: host, Surface: harnessenv.ChatGPTApp},
	}, stale.Add(-state.Limits.AgentTTL-time.Minute))
	apply(&core.Op{Kind: core.OpSweep, StaleAgents: []string{"joined-worker"}}, stale)
	apply(&core.Op{Kind: core.OpSweep}, now)
	if got := state.Agents["joined-worker"].Status; got != core.StatusArchived {
		t.Fatalf("setup: want archived Codex binding, got %s", got)
	}
	dir := t.TempDir()
	key, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	led, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"), "joined-codex-fixture", key)
	if err != nil {
		t.Fatal(err)
	}
	eng := engine.New(state, led, nil)
	eng.SetHostID("hub")
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { eng.Run(ctx); close(done) }()
	t.Cleanup(func() { stop(); <-done; _ = led.Close() })
	return eng
}

func joinedCodexWakeHub(eng *engine.Engine, reports chan<- engine.WakeResult) *httptest.Server {
	mux := http.NewServeMux()
	mux.Handle("POST /mcp", mcp.New(eng))
	mux.HandleFunc("POST /api/wake-owed", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			ID   uint64
			Host string
		}
		principal, _ := engine.HostPrincipalFrom(r.Context())
		if json.NewDecoder(r.Body).Decode(&request) != nil || request.Host != principal.HostID {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		owed, err := eng.HostWakeOwed(r.Context(), request.ID, request.Host)
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"owed": owed})
	})
	mux.HandleFunc("POST /api/wake-result", func(w http.ResponseWriter, r *http.Request) {
		var report engine.WakeResult
		if json.NewDecoder(r.Body).Decode(&report) != nil || !eng.ReportJoinedHostWakeResult(r.Context(), report) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"accepted": true})
		select {
		case reports <- report:
		case <-r.Context().Done():
		}
	})
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, release, err := eng.AuthenticateHost(r.Context(), r.Header.Get("X-Dibs-Local"))
		if err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		defer release()
		mux.ServeHTTP(w, r.WithContext(ctx))
	}))
}
