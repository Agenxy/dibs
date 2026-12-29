// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/logs"
	"github.com/agenxy/dibs/internal/testproxy"
)

// The engine, MCP board and host inventory produce every evidence field. In
// particular, this must not hand-insert joined_wake or native_app into JSON.
func TestJoinedDoctorSocketWithoutSelfWakeClaimThroughRealEngine(t *testing.T) {
	testJoinedDoctorReadsRealEngineWakeEvidence(t, false)
}

func TestJoinedDoctorReadsRealEngineWakeEvidenceWithRelay(t *testing.T) {
	testJoinedDoctorReadsRealEngineWakeEvidence(t, true)
}

func testJoinedDoctorReadsRealEngineWakeEvidence(t *testing.T, withRelay bool) {
	if runtime.GOOS == "windows" {
		t.Skip("the socket/process fixture requires Unix process starts")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CODEX_HOME", t.TempDir())
	profile := cliIPCProfile(t)
	t.Setenv("DIBS_DIR", profile)
	if err := os.WriteFile(filepath.Join(profile, "dibs.toml"), []byte(joinedQueueConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	stage := &engine.RequestStageTrace{}
	ctx = engine.WithRequestStageTrace(ctx, stage)
	streamLogs := logs.NewRing(128)
	previous := slog.Default()
	base := slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelDebug})
	slog.SetDefault(slog.New(logs.NewHandler(base, streamLogs)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	started := time.Now()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("joined doctor fixture failed after %s: %s",
				time.Since(started).Round(time.Millisecond), stage)
			for _, row := range streamLogs.Tail(0) {
				if strings.HasPrefix(row.Msg, "joined Claude observation ") || row.Msg == "wake stream ended" {
					t.Logf("%s %v", row.Msg, row.Attrs)
				}
			}
		}
	})
	mark := func(label string) {
		engine.MarkRequestStage(ctx, label)
		deadline, _ := ctx.Deadline()
		t.Logf("joined doctor fixture: elapsed=%s remaining=%s %s",
			time.Since(started).Round(time.Millisecond), time.Until(deadline).Round(time.Millisecond), stage)
	}
	mark("setup engine")
	eng := archivedCodexWakeEngine(t, "unrelated-host")
	mark("setup host credential")
	grant, err := eng.HostCredentialByHuman(ctx, "add", hostID(), "Doctor integration fixture")
	if err != nil {
		t.Fatal(err)
	}
	secret := grant["credential"].(string)
	joined, release, err := eng.AuthenticateHost(ctx, secret)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	mark("setup register fixture agents")
	register := func(name, thread, harness, surface string) string {
		t.Helper()
		info := &core.AgentInfo{HostID: hostID(), Harness: harness, Surface: surface}
		if withRelay && name == "doctor-code" {
			info.Surface = harnessenv.ClaudeDesktop
			info.ClaudeRelay = core.ClaudeRelayEnabled
		}
		result, err := eng.Do(joined, &core.Op{
			Kind: core.OpRegister, Name: name, AgentKind: core.KindPersistent,
			Nonce: name + "-fixture-nonce", SessionID: thread, V7Semantics: true,
			Agent: info,
		})
		if err != nil {
			t.Fatal(err)
		}
		return result["token"].(string)
	}
	code := register("doctor-code", joinedClaudeRelay, "Claude Code", "")
	register("doctor-cold", joinedClaudeTarget, "Claude Code", harnessenv.ClaudeDesktop)
	register("doctor-chatgpt", "889b0594-dd6a-46ad-b594-b83343d061d8", "codex", harnessenv.ChatGPTApp)
	reports := make(chan engine.WakeResult, 32)
	backend := joinedCodexWakeHub(eng, reports)
	defer backend.Close()
	backendURL, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := testproxy.New(backendURL, nil)
	hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/hosts" {
			// The peer fixture expects the legacy header; real doctor uses
			// the dedicated joined-host header. Adapt only the fixture.
			if key := r.Header.Get(hostauth.Header); key != "" {
				r.Header.Set("X-Dibs-Local", key)
			}
			proxy.ServeHTTP(w, r)
			return
		}
		_, done, err := eng.AuthenticateHost(r.Context(), r.Header.Get(hostauth.Header))
		if err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		defer done()
		_ = json.NewEncoder(w).Encode(map[string]any{"hosts": eng.HostBridges()})
	}))
	defer func() { cancel(); hub.Close() }()
	pinAntigravityWakeHub(t, hub, profile, secret)
	selfCtx, stopSelf := context.WithCancel(ctx)
	defer stopSelf()
	mark("setup self-wake attachment")
	attachJoinedClaudeSelfWake(t, selfCtx, eng, "doctor-code", code, hub, secret)
	// Self-wake identity installs its own isolated HOME. Put the app records
	// there, not in the prior HOME which no observer will subsequently read.
	mark("setup Claude evidence files")
	writeJoinedClaudeEvidence(t, withRelay)
	mark("setup cold Claude observation")
	if obs := observeHostClaude(joinedClaudeTarget); !obs.Cold {
		t.Fatalf("setup: fixture is not a cold Desktop session: %+v", obs)
	}
	b := newWakeBridge(hub.URL, secret, hostID(), map[string]boardconfig.WakeExec{
		"codex": {Argv: []string{"codex", "queue", "--thread", "{thread}", "--message", "{message}"}},
	})
	b.client, b.streams = hub.Client(), hub.Client()
	b.claudeObservation = true
	observed := make(chan engine.ClaudeHostObservation, 8)
	b.observeClaude = func(thread string) engine.ClaudeHostObservation {
		obs := observeHostClaude(thread)
		select {
		case observed <- obs:
		default:
		}
		return obs
	}
	bridgeCtx, stopBridge := context.WithCancel(ctx)
	defer stopBridge()
	mark("setup joined bridge attachment")
	bridgeRun := startJoinedWakeBridge(t, bridgeCtx, b, stage)
	waitJoinedBridge(t, ctx, eng, bridgeRun)
	mark("setup await host observation")
	select {
	case obs := <-observed:
		t.Logf("real host observation: %+v", obs)
	case <-ctx.Done():
		t.Fatal("setup: the engine never requested its Claude observation")
	}
	mark("setup await accepted host observation")
	select {
	case report := <-reports:
		t.Logf("accepted host observation: %+v", report.ClaudeHost)
		assertJoinedObservationTrace(t, streamLogs, report.ID)
	case <-ctx.Done():
		t.Fatal("setup: the engine never accepted its Claude observation")
	}
	mark("doctor real evidence assertions")
	var lastOutput string
	assert := func(want map[string]string) bool {
		t.Helper()
		out, _ := captureStdout(t, func() error { return doctor([]string{"--json"}) })
		lastOutput = out
		var report doctorReport
		if err := json.Unmarshal([]byte(out), &report); err != nil {
			t.Fatalf("doctor JSON: %v: %s", err, out)
		}
		matched := 0
		for name, message := range want {
			level := "warning"
			if strings.HasPrefix(message, "self-wake bridge attached") || strings.HasPrefix(message, "host bridge advertises") ||
				strings.HasPrefix(message, "eligible live opt-in") {
				level = "ok"
			}
			for _, check := range report.Checks {
				if check.Level == level && strings.Contains(check.What, "joined wake coverage:") &&
					strings.Contains(check.What, name+": ") && strings.Contains(check.What, message) {
					if strings.HasPrefix(message, "no self-wake bridge") &&
						!strings.Contains(check.Fix, "update or restart") {
						continue
					}
					matched++
					break
				}
			}
		}
		return matched == len(want)
	}
	wait := func(want map[string]string) {
		t.Helper()
		first := true
		for !assert(want) {
			if first {
				t.Logf("initial doctor result for %v: %s", want, lastOutput)
				first = false
			}
			select {
			case <-ctx.Done():
				t.Fatalf("doctor never observed real engine evidence: %s", lastOutput)
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	cold := "contact-only: cold Claude Desktop target identified"
	if withRelay {
		cold = "eligible live opt-in Claude Desktop relay route recorded"
	}
	wait(map[string]string{
		"doctor-code":    "self-wake bridge attached for the current binding",
		"doctor-cold":    cold,
		"doctor-chatgpt": "host bridge advertises native IPC/no-navigation support and canonical queue; thread binding recorded; delivery acceptance not measured",
	})
	stopBridge()
	wait(map[string]string{
		"doctor-code":    "self-wake bridge attached for the current binding",
		"doctor-cold":    "missing its host bridge",
		"doctor-chatgpt": "no host bridge attached for native IPC/queue",
	})
	stopSelf()
	// Cancelling the bridge does not remove the harness socket. Its existence
	// is not permission to add a second, foreign peer writer on this host.
	conn, err := net.DialTimeout("unix", os.Getenv("CLAUDE_CODE_MESSAGING_SOCKET"), time.Second)
	if err != nil {
		t.Fatalf("setup: the unclaimed harness socket must still exist: %v", err)
	}
	_ = conn.Close()
	if !withRelay {
		wait(map[string]string{"doctor-code": "no self-wake bridge attached for the current binding"})
	}
}

func assertJoinedObservationTrace(t *testing.T, ring *logs.Ring, request uint64) {
	t.Helper()
	seen := map[string]bool{}
	for _, row := range ring.Tail(0) {
		if row.Attrs["request"] == request {
			seen[row.Msg] = true
		}
	}
	for _, stage := range []string{
		"joined Claude observation enqueued", "joined Claude observation forwarding", "joined Claude observation received",
	} {
		if !seen[stage] {
			t.Errorf("missing %q for observation request %d", stage, request)
		}
	}
}
