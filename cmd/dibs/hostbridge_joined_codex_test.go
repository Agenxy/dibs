// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

func joinedCodexWakeHub(eng *engine.Engine, reports chan<- engine.WakeResult, skew ...time.Duration) *httptest.Server {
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
		if json.NewDecoder(r.Body).Decode(&report) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if o := report.CodexObservation; len(skew) > 0 && o != nil && o.Contact != nil {
			o.Contact.ObservedAt = o.Contact.ObservedAt.Add(skew[0])
			if !o.Contact.StartedAt.IsZero() {
				o.Contact.StartedAt = o.Contact.StartedAt.Add(skew[0])
			}
		}
		if !eng.ReportJoinedHostWakeResult(r.Context(), report) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"accepted": true})
		if report.CodexObservation != nil && report.CodexObservation.Startup != nil {
			return
		}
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

func TestJoinedCodexReadsTurnFailuresOnTheHostBridge(t *testing.T) {
	verifyJoinedCodexTurnFailures(t, false, 0)
}

func TestJoinedCodexHeldContactWaitsForAnotherRunningTurn(t *testing.T) {
	for _, tc := range []struct {
		name string
		skew time.Duration
	}{{"same-clock", 0}, {"ahead", 5 * time.Minute}, {"behind", -5 * time.Minute}} {
		t.Run(tc.name, func(t *testing.T) { verifyJoinedCodexTurnFailures(t, true, tc.skew) })
	}
}

func verifyJoinedCodexTurnFailures(t *testing.T, busy bool, skew time.Duration) {
	t.Helper()
	const host = "joined-workstation"
	app := testcodexipc.Start(t, "sequence", nil)
	t.Setenv("DIBS_DIR", cliIPCProfile(t))
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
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
	reports := make(chan engine.WakeResult, 8)
	hub := joinedCodexWakeHub(eng, reports, skew)
	defer func() {
		cancel()
		hub.Close()
	}()
	human, detach, relayAttachErr := eng.AttachHumanRelay()
	if relayAttachErr != nil {
		t.Fatal(relayAttachErr)
	}
	defer detach()
	b := newWakeBridge(hub.URL, credential["credential"].(string), host, map[string]boardconfig.WakeExec{
		"codex": {Argv: []string{"codex", "queue", "--thread", "{thread}", "--message", "{message}"}},
	})
	b.client, b.streams = hub.Client(), hub.Client()
	bridgeRun := startJoinedWakeBridge(t, ctx, b)
	waitJoinedBridge(t, ctx, eng, bridgeRun)

	record := joinedCodexRollout(t, testcodexipc.Thread)
	send := func(body string) {
		t.Helper()
		if _, err := eng.Do(ctx, &core.Op{
			Kind: core.OpSendMessage, Token: sender["token"].(string), To: "joined-worker",
			MsgType: core.MsgRequest, RequestPriority: "high", Body: body,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i, body := range []string{"private first ask", "private second ask"} {
		send(body)
		select {
		case r := <-reports:
			if !r.OK || r.CodexTurn == nil || r.CodexTurn.OfferedAt.IsZero() {
				t.Fatalf("native delivery did not report its exact receipt: %+v", r)
			}
			id := r.CodexTurn.ID
			at := time.Now()
			record("event_msg", at, map[string]any{"type": "task_started", "turn_id": id})
			record("event_msg", at.Add(time.Millisecond), map[string]any{
				"type": "task_complete", "turn_id": id, "duration_ms": 1,
				"error": map[string]string{"message": "private failed turn details", "codex_error_info": "context_window_exceeded"},
			})
			if busy && i == 1 {
				record("event_msg", at.Add(2*time.Millisecond), map[string]any{"type": "task_started", "turn_id": "newer-running-turn"})
			}
		case <-ctx.Done():
			t.Fatal("joined host did not report native input")
		}
	}
	select {
	case r := <-reports:
		if r.CodexObservation == nil ||
			r.CodexObservation.Turns[0].Failure != core.ContactContextFull ||
			r.CodexObservation.Turns[1].Failure != core.ContactContextFull {
			t.Fatalf("joined host did not diagnose both exact receipts: %+v", r)
		}
	case <-ctx.Done():
		t.Fatal("the pair was never inspected on the joined host")
	}
	if busy {
		// The diagnosis must ask the destination host before deciding whether
		// to post. Pick it out by its read-only receipt, without a test-only flag.
		select {
		case n := <-human:
			t.Fatalf("a newer running turn did not defer the diagnosed contact: %+v", n)
		case r := <-reports:
			raw, _ := json.Marshal(r.CodexObservation)
			if !strings.Contains(string(raw), "newer-running-turn") {
				t.Fatalf("missing current destination turn in %s", raw)
			}
		case <-ctx.Done():
			t.Fatal("no read-only contact check followed the diagnosed pair")
		}
		quiet := time.NewTimer(350 * time.Millisecond)
		defer quiet.Stop()
		select {
		case n := <-human:
			t.Fatalf("the busy observation did not defer the alert: %+v", n)
		case <-quiet.C:
		}
		return
	}

	select {
	case n := <-human:
		if n.Contact == nil || !strings.Contains(n.Contact.OpenHint, "context is full") ||
			strings.Contains(n.Contact.OpenHint, "private failed turn details") || len(app.Inputs()) != 2 {
			t.Fatalf("wrong joined Codex contact or wake count: %+v (%d inputs)", n, len(app.Inputs()))
		}
	case <-ctx.Done():
		t.Fatal("diagnosed joined Codex failures did not reach human contact")
	}
}

func TestJoinedCodexObservesExistingFailuresOnAttach(t *testing.T) {
	const (
		host   = "joined-workstation"
		thread = "01a10520-0000-7000-8000-000000000056"
	)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	eng := archivedCodexWakeEngine(t, "unrelated-host")
	credential, err := eng.HostCredentialByHuman(ctx, "add", host, "Joined Codex fixture")
	if err != nil {
		t.Fatal(err)
	}
	secret := credential["credential"].(string)
	joinedCtx, release, err := eng.AuthenticateHost(ctx, secret)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := eng.Do(joinedCtx, &core.Op{
		Kind: core.OpRegister, Name: "startup-worker", SessionID: thread,
		Agent: &core.AgentInfo{Harness: "Codex", HostID: host, Surface: harnessenv.ChatGPTApp},
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", t.TempDir())
	record := joinedCodexRollout(t, thread)
	at := time.Now().Add(-time.Minute)
	for i := range core.CodexTurnFailureThreshold {
		id := fmt.Sprintf("fixture-ended-%d", i)
		record("event_msg", at, map[string]any{"type": "task_started", "turn_id": id})
		at = at.Add(time.Second)
		record("event_msg", at, map[string]any{
			"type": "task_complete", "turn_id": id, "last_agent_message": nil,
			"error": map[string]any{"codex_error_info": "cyber_policy"},
		})
		at = at.Add(time.Second)
	}
	rollout := filepath.Join(os.Getenv("CODEX_HOME"), "sessions", "rollout-fixture-"+thread+".jsonl")
	if err := os.Chtimes(rollout, at, at); err != nil {
		t.Fatal(err)
	}
	for _, completed := range harnessenv.ReadRecentWakeTurn(ctx, thread, time.Now()).Completed {
		if completed.StartedAt.IsZero() || completed.Outcome == "" || completed.Outcome == core.CodexTurnSucceeded {
			t.Fatalf("setup: rollout does not show all pre-existing failures: %+v", completed)
		}
	}
	reports := make(chan engine.WakeResult, 8)
	hub := joinedCodexWakeHub(eng, reports)
	defer func() {
		cancel()
		hub.Close()
	}()
	b := newWakeBridge(hub.URL, secret, host, nil)
	b.client, b.streams = hub.Client(), hub.Client()
	bridgeRun := startJoinedWakeBridge(t, ctx, b)
	waitJoinedBridge(t, ctx, eng, bridgeRun)
	waitStuck := func(want bool) {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			board, err := eng.Board(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range board["agents"].([]map[string]any) {
				if row["id"] == "startup-worker" && (row["turn"] == "stuck") == want {
					return
				}
			}
			select {
			case <-deadline:
				t.Fatalf("joined startup stuck state did not reach %t: %+v", want, board["agents"])
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	waitStuck(true)
	bridgeRun.stop()
	<-bridgeRun.done
	record("event_msg", at, map[string]any{"type": "task_started", "turn_id": "fixture-recovered"})
	at = at.Add(time.Second)
	record("event_msg", at, map[string]any{
		"type": "task_complete", "turn_id": "fixture-recovered", "last_agent_message": "fixture completed normally",
	})
	if err := os.Chtimes(rollout, at, at); err != nil {
		t.Fatal(err)
	}
	if completed := harnessenv.ReadRecentWakeTurn(ctx, thread, time.Now()).Completed[0]; completed.Outcome != core.CodexTurnSucceeded {
		t.Fatalf("setup: rollout is missing the later success: %+v", completed)
	}
	bridgeRun = startJoinedWakeBridge(t, ctx, b)
	waitJoinedBridge(t, ctx, eng, bridgeRun)
	waitStuck(false)
	if len(reports) != 0 {
		t.Fatal("startup observation produced a delivery report without mail")
	}
}

func joinedCodexRollout(t *testing.T, thread string) func(string, time.Time, map[string]any) {
	t.Helper()
	dir := filepath.Join(os.Getenv("CODEX_HOME"), "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-fixture-"+thread+".jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	write := func(kind string, at time.Time, payload map[string]any) {
		t.Helper()
		if err := json.NewEncoder(f).Encode(map[string]any{"type": kind, "timestamp": at.UTC(), "payload": payload}); err != nil {
			t.Fatal(err)
		}
	}
	write("session_meta", time.Now(), map[string]any{"id": thread})
	return write
}
