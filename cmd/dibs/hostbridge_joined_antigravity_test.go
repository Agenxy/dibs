// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/agenxy/dibs/internal/wakeexec"
)

const joinedWakeThread = "01a10520-0000-7000-8000-000000000107"

// The installed desktop's RPC boundary is the only substitute in the
// end-to-end wake. The adapter is present on a branch with the native route.
// This test can also be copied alone onto the unmodified pre-feature tree.
var setJoinedWakeDesktop func(*wakeBridge, func(context.Context, string, string) (func(context.Context, string) error, error))

func TestJoinedAntigravityWakeThroughStream(t *testing.T) {
	for _, settle := range []bool{false, true} {
		name := map[bool]string{false: "accept", true: "original mail read during preflight"}[settle]
		t.Run(name, func(t *testing.T) { testJoinedWakeThroughStream(t, settle) })
	}
}

func testJoinedWakeThroughStream(t *testing.T, settle bool) {
	const host = "joined-workstation"
	eng := joinedWakeEngine(t)
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	do := func(op core.Op) core.Result {
		t.Helper()
		out, err := eng.Do(ctx, &op)
		if err != nil {
			t.Fatal("fixture operation failed", err)
		}
		return out
	}
	credential, err := eng.HostCredentialByHuman(ctx, "add", host, "Joined wake fixture")
	if err != nil {
		t.Fatal(err)
	}
	secret := credential["credential"].(string)
	workspace := t.TempDir()
	worker := do(core.Op{
		Kind: core.OpRegister, Name: "joined-worker", SessionAlias: joinedWakeThread, V7Semantics: true,
		Agent: &core.AgentInfo{Harness: "antigravity", HostID: host, CWD: workspace},
	})["token"].(string)
	proof := do(core.Op{Kind: core.OpAntigravityBinding, Token: worker, SessionID: joinedWakeThread})
	if proof["changed"] != true {
		t.Fatalf("fixture has no conversation binding: %v", proof)
	}
	sender := do(core.Op{Kind: core.OpRegister, Name: "sender"})["token"].(string)

	checking := make(chan struct{}, 1)
	release := make(chan struct{})
	var submitted, fallback, fenced, opened atomic.Int32
	desktop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/conversations/"+joinedWakeThread || r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var text string
		if json.NewDecoder(r.Body).Decode(&text) != nil || text != wakeexec.Compose("notify") || fenced.Load() != 2 {
			t.Error("desktop received a wake without the exact notice and freshness check")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		submitted.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer desktop.Close()

	reports := make(chan engine.WakeResult, 1)
	hub := joinedWakeHub(t, eng, reports, &fenced)
	defer hub.Close()
	b := newWakeBridge(hub.URL, secret, host, map[string]boardconfig.WakeExec{})
	b.client, b.streams = hub.Client(), hub.Client()
	b.run = func(_, _ []string, _, _ string, _, _ time.Duration) wakeexec.CommandOutcome {
		fallback.Add(1)
		return wakeexec.CommandOutcome{}
	}
	b.show = harnessenv.Shower{Open: func([]string) error {
		opened.Add(1)
		return nil
	}}
	if setJoinedWakeDesktop != nil {
		setJoinedWakeDesktop(b, func(ctx context.Context, thread, cwd string) (func(context.Context, string) error, error) {
			if thread != joinedWakeThread || cwd != workspace || fenced.Load() != 1 {
				return nil, fmt.Errorf("unexpected desktop context %q, %q", thread, cwd)
			}
			checking <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return func(ctx context.Context, notice string) error {
				return postJoinedWakeFixture(ctx, desktop, thread, notice)
			}, nil
		})
	}

	streamCtx, stopStream := context.WithCancel(ctx)
	stream := make(chan error, 1)
	go func() { stream <- b.attachOnce(streamCtx) }()
	defer func() {
		stopStream()
		if err := <-stream; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("closing the fixture stream: %v", err)
		}
	}()
	for len(eng.HostBridges()) == 0 {
		select {
		case <-ctx.Done():
			t.Fatal("setup: joined wake stream did not attach")
		case <-time.After(10 * time.Millisecond):
		}
	}
	mail := do(core.Op{
		Kind: core.OpSendMessage, Token: sender, To: "joined-worker", MsgType: core.MsgNotify,
		Body: "mail body stays on the board",
	})["msg_serial"].(uint64)
	select {
	case <-checking:
	case <-ctx.Done():
		t.Fatal("attached joined wake stream never reached its Antigravity desktop")
	}
	if settle {
		do(core.Op{Kind: core.OpAckMessage, Token: worker, MsgSerial: mail})
	}
	close(release)
	select {
	case report := <-reports:
		want, count := "accepted", int32(1)
		if settle {
			want, count = "settled", 0
		}
		if report.NativeDelivery != want || (!settle && !report.OK) || fenced.Load() != 2 ||
			submitted.Load() != count || fallback.Load() != 0 || opened.Load() != 0 {
			t.Fatalf("joined wake report=%+v checks=%d app writes=%d commands=%d opens=%d", report,
				fenced.Load(), submitted.Load(), fallback.Load(), opened.Load())
		}
	case <-ctx.Done():
		t.Fatal("joined Antigravity wake did not report its attempt")
	}
}

func joinedWakeEngine(t *testing.T) *engine.Engine {
	t.Helper()
	dir := t.TempDir()
	key, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	led, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"), "wake-fixture", key)
	if err != nil {
		t.Fatal(err)
	}
	state := core.NewState("hub", core.DefaultLimits())
	if _, err = led.Replay(state); err != nil {
		t.Fatal(err)
	}
	eng := engine.New(state, led, nil)
	eng.SetHostID("hub")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { eng.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; _ = led.Close() })
	return eng
}

func postJoinedWakeFixture(ctx context.Context, desktop *httptest.Server, thread, notice string) error {
	body, err := json.Marshal(notice)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, desktop.URL+"/conversations/"+thread, bytes.NewReader(body))
	if err != nil {
		return err
	}
	reply, err := desktop.Client().Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = reply.Body.Close() }()
	if reply.StatusCode != http.StatusNoContent {
		return fmt.Errorf("desktop declined the notice: HTTP %d", reply.StatusCode)
	}
	return nil
}

func joinedWakeHub(t *testing.T, eng *engine.Engine, reports chan<- engine.WakeResult, fenced *atomic.Int32) *httptest.Server {
	t.Helper()
	server := mcp.New(eng)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, release, err := eng.AuthenticateHost(r.Context(), r.Header.Get("X-Dibs-Local"))
		if err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		defer release()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/mcp":
			server.ServeHTTP(w, r.WithContext(ctx))
		case "/api/wake-owed":
			var args struct {
				ID   uint64
				Host string
			}
			if json.NewDecoder(r.Body).Decode(&args) != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			principal, _ := engine.HostPrincipalFrom(ctx)
			if args.Host != principal.HostID {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			owed, err := eng.HostWakeOwed(ctx, args.ID, args.Host)
			if err != nil {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			fenced.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]bool{"owed": owed})
		case "/api/wake-result":
			var result engine.WakeResult
			if json.NewDecoder(r.Body).Decode(&result) != nil || !eng.ReportJoinedHostWakeResult(ctx, result) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			reports <- result
			_ = json.NewEncoder(w).Encode(map[string]bool{"accepted": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}
