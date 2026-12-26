// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/antigravity"
	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/mcp"
	"github.com/agenxy/dibs/internal/testcodexipc"
	"github.com/agenxy/dibs/internal/wakeexec"
)

type wake835Receipt struct {
	result engine.WakeResult
	status int
}

type wake835Client struct {
	*http.Client
	attach   chan struct{}
	receipts chan wake835Receipt
}

func wake835Joined(f hostHumanDaemonFixture, credential string, dropReport ...func(engine.WakeResult) bool) wake835Client {
	attach := make(chan struct{}, 16)
	receipts := make(chan wake835Receipt, 64)
	return wake835Client{attach: attach, receipts: receipts, Client: &http.Client{
		Transport: guestRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			request := req.Clone(req.Context())
			request.Header.Del("X-Dibs-Local")
			request.Header.Set(hostauth.Header, credential)
			if request.Header.Get("MCP-Protocol-Version") == "" {
				request.Header.Set("MCP-Protocol-Version", "2026-07-28")
			}
			var result engine.WakeResult
			if request.URL.Path == "/api/wake-result" && req.GetBody != nil {
				copy, err := req.GetBody()
				if err != nil {
					return nil, err
				}
				err = json.NewDecoder(copy).Decode(&result)
				_ = copy.Close()
				if err != nil {
					return nil, err
				}
			}
			if request.URL.Path == "/api/wake-result" && len(dropReport) > 0 && dropReport[0](result) {
				receipts <- wake835Receipt{result: result}
				return nil, fmt.Errorf("fixture dropped wake receipt before POST")
			}
			resp, err := f.join.Transport.RoundTrip(request)
			if err == nil && isEventStream(resp) && request.URL.Path == "/mcp" {
				attach <- struct{}{}
			} else if err == nil && !isEventStream(resp) && request.Header.Get("Accept") == "text/event-stream" {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
				_ = resp.Body.Close()
				resp.Body = io.NopCloser(bytes.NewReader(body))
				fmt.Printf("scratch join stream refusal %s %s HTTP %d: %s\n", request.Method, request.URL.Path, resp.StatusCode, body)
			}
			if err == nil && request.URL.Path == "/api/wake-result" {
				receipts <- wake835Receipt{result, resp.StatusCode}
			}
			return resp, err
		}),
	}}
}

func wake835Call(t *testing.T, f hostHumanDaemonFixture, client wake835Client, name string, args, meta map[string]any) map[string]any {
	t.Helper()
	result, err := wake835TryCall(f, client, name, args, meta)
	if err != nil {
		t.Fatalf("joined TLS MCP %s: %v", name, err)
	}
	return result
}

func wake835TryCall(f hostHumanDaemonFixture, client wake835Client, name string, args, meta map[string]any) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	request, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
		"name": name, "arguments": args, "_meta": meta,
	}})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", f.joinURL+"/mcp", bytes.NewReader(request))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Result struct {
			IsError bool
			Content []struct{ Text string }
		}
		Error any
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 || out.Error != nil || len(out.Result.Content) != 1 || out.Result.IsError {
		return nil, fmt.Errorf("HTTP %d, RPC %v, content: %v", resp.StatusCode, out.Error, out.Result.Content)
	}
	var data map[string]any
	err = json.Unmarshal([]byte(out.Result.Content[0].Text), &data)
	return data, err
}

func wake835Register(t *testing.T, f hostHumanDaemonFixture, client wake835Client, name, harness, surface, thread string, extra map[string]any) map[string]any {
	t.Helper()
	meta := map[string]any{}
	if surface != "" {
		meta[mcp.SurfaceMetaKey] = surface
	}
	if thread != "" {
		meta[mcp.SessionMetaKey] = thread
	}
	if strings.EqualFold(harness, "codex") && thread != "" {
		meta["threadId"] = thread
	}
	for k, v := range extra {
		meta[k] = v
	}
	args := map[string]any{"name": name, "nonce": "fixture-nonce-" + name, "kind": "persistent", "harness": harness, "cwd": t.TempDir()}
	if thread != "" {
		args["session_id"] = thread
	}
	row := wake835Call(t, f, client, "register", args, meta)
	wake835Call(t, f, client, "check_in", map[string]any{"token": row["token"]}, meta)
	return row
}

func wake835Mail(t *testing.T, f hostHumanDaemonFixture, sender, to any, subject string) float64 {
	t.Helper()
	result := f.tool(t, "send", map[string]any{"token": sender, "to": to, "type": "question", "body": subject})
	n, ok := result["msg_serial"].(float64)
	if !ok || n == 0 {
		t.Fatalf("hub did not record mail: %v", result)
	}
	return n
}

func wake835HostBridge(t *testing.T, f hostHumanDaemonFixture, client wake835Client, host string, routes map[string]boardconfig.WakeExec) *wakeBridge {
	t.Helper()
	b := newWakeBridge(f.joinURL, "scratch-only", host, routes)
	b.client, b.streams = client.Client, client.Client
	b.humanUI = nil
	b.verifyAntigravity = nil
	b.prepareAntigravity = nil
	b.run = func(_, _ []string, _, _ string, _, _ time.Duration) wakeexec.CommandOutcome {
		t.Error("fixture blocked an unexpected command fallback")
		return wakeexec.CommandOutcome{}
	}
	b.show = harnessenv.Shower{Open: func([]string) error {
		t.Error("fixture blocked an unexpected app open")
		return fmt.Errorf("opens disabled")
	}}
	return b
}

func wake835Start(t *testing.T, ctx context.Context, b *wakeBridge, client wake835Client) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- b.follow(ctx) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("joined bridge stopped: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	select {
	case <-client.attach:
	case <-ctx.Done():
		t.Fatal("no real join SSE attachment")
	}
	return stop
}

func wake835WaitDisconnected(t *testing.T, ctx context.Context, f hostHumanDaemonFixture, client wake835Client) {
	t.Helper()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.joinURL+"/api/hosts", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var inventory struct {
			Hosts []json.RawMessage `json:"hosts"`
		}
		err = json.NewDecoder(resp.Body).Decode(&inventory)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || err != nil || inventory.Hosts == nil {
			t.Fatalf("could not verify joined host inventory: status=%d decode=%v", resp.StatusCode, err)
		}
		if len(inventory.Hosts) == 0 {
			return
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("joined host never disappeared from the inventory")
		}
	}
}

func wake835Report(t *testing.T, ctx context.Context, client wake835Client, match func(wake835Receipt) bool, observed ...func(wake835Receipt)) wake835Receipt {
	t.Helper()
	for {
		select {
		case r := <-client.receipts:
			for _, observe := range observed {
				observe(r)
			}
			t.Logf("join receipt HTTP=%d request=%d native=%q attestation=%t claude=%t ok=%v", r.status, r.result.ID, r.result.NativeDelivery, r.result.Attestation != "", r.result.ClaudeHost != nil, r.result.OK)
			if match(r) {
				return r
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for the expected real join wake receipt")
			return wake835Receipt{}
		}
	}
}

func wake835OwnSocket(t *testing.T, ctx context.Context, f hostHumanDaemonFixture, client wake835Client, row map[string]any, thread string) (<-chan string, *inboxWatcher) {
	t.Helper()
	sock := sockPath(t)
	lines := listenLines(t, sock)
	prev := threadServed()
	noteThread(thread)
	t.Cleanup(func() { noteThread(prev) })
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", sock)
	t.Setenv("CLAUDE_CODE_MESSAGING_TOKEN", "joined-fixture-token")
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	sidecars := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(sidecars, 0o700); err != nil {
		t.Fatal(err)
	}
	writeJoinedClaudeFixture(t, filepath.Join(sidecars, strconv.Itoa(os.Getppid())+".json"), map[string]any{
		"sessionId": thread, "messagingSocketPath": sock,
	})
	if selfWakeSession(sock) != thread {
		t.Fatal("setup: fake harness sidecar did not bind the actual fixture socket")
	}
	var watcher inboxWatcher
	watcher.startFor(ctx, client.Client, f.joinURL+"/mcp", "scratch-only", row["agent_id"].(string), row["token"].(string), 0)
	waitRelayFixture(t, ctx, client.attach, "self-wake subscription acknowledged at real join listener")
	return lines, &watcher
}

func TestWake835ActualJoinedMatrix(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Claude desktop sidecars and native process evidence are macOS fixtures")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex"))
	t.Setenv("DIBS_DIR", cliIPCProfile(t))
	t.Setenv("DIBS_TEST_FORBID_APP_OPEN", "1")
	t.Setenv("DIBS_NOTIFY", "off")
	f := hostHumanRecoveryDaemon(t)
	sender := f.tool(t, "register", map[string]any{"name": "835-hub-source", "nonce": "fixture-sender"})["token"]
	f.tool(t, "check_in", map[string]any{"token": sender})
	t.Run("1_claude_own_bridge_idle", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
		defer cancel()
		cred := f.admin(t, "add", "matrix-claude-idle")
		client := wake835Joined(f, cred)
		thread := "077beed2-ffd4-4547-be6a-5dec9aef49d1"
		row := wake835Register(t, f, client, "claude-idle", "Claude Code", harnessenv.ClaudeDesktop, thread, nil)
		wake835Call(t, f, client, "hook_poll", map[string]any{"session_id": thread, "event": "Stop"}, map[string]any{"com.dibs/token": row["token"]})
		lines, watcher := wake835OwnSocket(t, ctx, f, client, row, thread)
		serial := wake835Mail(t, f, sender, row["agent_id"], "835 idle Claude own bridge marker")
		got := collect(lines, 2, 4*time.Second)
		if len(got) != 2 || !strings.Contains(got[1], "835 idle Claude own bridge marker") {
			t.Fatalf("serial %v did not enter Claude fixture socket: %v", serial, got)
		}
		if extra := collect(lines, 1, 350*time.Millisecond); len(extra) != 0 {
			t.Fatalf("second socket write for %v", serial)
		}
		t.Logf("PASS serial=%v entered exactly one fixture socket frame, watcher cursor=%v", serial, watcher.sinceOf(row["agent_id"].(string)))
	})
	t.Run("2_claude_no_loaded_bridge_relay", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 16*time.Second)
		defer cancel()
		const host = "matrix-claude-relay"
		client := wake835Joined(f, f.admin(t, "add", host))
		target := wake835Register(t, f, client, "claude-target", "Claude Code", harnessenv.ClaudeDesktop, joinedClaudeTarget, nil)
		relay := wake835Register(t, f, client, "claude-relay", "Claude Code", harnessenv.ClaudeDesktop, joinedClaudeRelay, nil)
		wake835Call(t, f, client, "hook_poll", map[string]any{"session_id": joinedClaudeRelay, "event": "Stop"}, map[string]any{"com.dibs/token": relay["token"]})
		writeJoinedClaudeEvidence(t, true)
		b := wake835HostBridge(t, f, client, host, nil)
		b.claudeObservation = true
		b.observeClaude = observeHostClaude
		wake835Start(t, ctx, b, client)
		lines, _ := wake835OwnSocket(t, ctx, f, client, relay, joinedClaudeRelay)
		for {
			_, err := wake835TryCall(f, client, "update", map[string]any{"token": relay["token"], "claude_relay": true}, nil)
			if err == nil {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatalf("relay setup never verified: %v", err)
			case <-time.After(150 * time.Millisecond):
			}
		}
		serial := wake835Mail(t, f, sender, target["agent_id"], "835 cold target private marker")
		got := collect(lines, 2, 6*time.Second)
		if len(got) != 2 || !strings.Contains(got[1], "new question from 835-hub-source") || strings.Contains(got[1], "cold target private marker") {
			t.Fatalf("serial %v no safe relay socket notice: %v", serial, got)
		}
		inbox := wake835Call(t, f, client, "inbox", map[string]any{"token": relay["token"]}, nil)
		data, _ := json.Marshal(inbox)
		if !strings.Contains(string(data), `"claude_relay_session":"`+joinedClaudeCold+`"`) || strings.Contains(string(data), "cold target private marker") {
			t.Fatalf("no exact relay action or leaked target text in fixture inbox: %s", data)
		}
		if extra := collect(lines, 1, 350*time.Millisecond); len(extra) != 0 {
			t.Fatal("relay was woken twice")
		}
		t.Logf("PASS serial=%v -> opted-in joined relay socket, MCP inbox action names %s", serial, joinedClaudeCold)
	})
	for _, scenario := range []string{"idle", "active", "reconnect"} {
		t.Run("codex_"+scenario, func(t *testing.T) {
			started := time.Now()
			ctx, cancel := context.WithTimeout(t.Context(), 14*time.Second)
			defer cancel()
			deadline, _ := ctx.Deadline()
			diagnostic := &wake835CodexDiagnostic{stage: "host-admin-add", started: started, deadline: deadline}
			defer diagnostic.logFailure(t)
			t.Cleanup(func() { diagnostic.logFailure(t) })
			host := "matrix-codex-" + scenario
			client := wake835Joined(f, f.admin(t, "add", host))
			mode := scenario
			if mode == "reconnect" {
				mode = "idle"
			}
			diagnostic.stage = "native-app-start"
			app := testcodexipc.Start(t, mode, nil)
			diagnostic.inputs = app.Inputs
			t.Cleanup(func() { diagnostic.stage = "cleanup/native-app" })
			diagnostic.stage = "joined-register/check_in"
			row := wake835Register(t, f, client, "codex-"+scenario, "Codex", harnessenv.ChatGPTApp, testcodexipc.Thread, nil)
			t.Cleanup(func() {
				diagnostic.stage = "cleanup/release-session"
				wake835Call(t, f, client, "update", map[string]any{"token": row["token"], "release_session": true}, nil)
				diagnostic.stage = "cleanup/sign-off"
				wake835Call(t, f, client, "sign_off", map[string]any{"token": row["token"]}, nil)
			})
			if scenario != "active" {
				diagnostic.stage = "joined-hook-poll"
				wake835Call(t, f, client, "hook_poll", map[string]any{"session_id": testcodexipc.Thread, "event": "Stop"}, map[string]any{"com.dibs/token": row["token"]})
			}
			b := wake835HostBridge(t, f, client, host, map[string]boardconfig.WakeExec{
				"codex": {Argv: []string{"codex", "queue", "--thread", "{thread}", "--message", "{message}"}},
			})
			diagnostic.stage = "bridge-attach"
			t.Cleanup(func() { diagnostic.logFailure(t) })
			stop := wake835Start(t, ctx, b, client)
			t.Cleanup(func() { diagnostic.stage = "cleanup/bridge-stop" })
			if scenario == "reconnect" {
				diagnostic.stage = "bridge-disconnect"
				stop()
				wake835WaitDisconnected(t, ctx, f, client)
				t.Log("previously attached bridge disconnected; authenticated /api/hosts returned zero attached hosts")
			}
			diagnostic.stage = "hub-mail-send"
			serial := wake835Mail(t, f, sender, row["agent_id"], "835 test private codex payload")
			if scenario == "reconnect" {
				diagnostic.stage = "pre-attach-input-check"
				if got := len(app.Inputs()); got != 0 {
					diagnostic.fatalf(t, "mail delivered before the host bridge attached: %d", got)
				}
				diagnostic.stage = "bridge-reattach"
				wake835Start(t, ctx, b, client)
			}
			diagnostic.stage = "native-receipt"
			r := wake835Report(t, ctx, client, func(r wake835Receipt) bool {
				return r.result.NativeDelivery != "" && r.result.CodexObservation == nil
			}, diagnostic.observe)
			wantNative := "accepted"
			if mode == "active" {
				wantNative = "steered"
			}
			if !r.result.OK || r.result.NativeDelivery != wantNative || r.status != 200 {
				diagnostic.fatalf(t, "native delivery for serial %v wanted %s: %v", serial, wantNative, r)
			}
			diagnostic.stage = "input-check/after-1.1s-duplicate-window"
			time.Sleep(1100 * time.Millisecond)
			inputs := app.Inputs()
			method := "thread-follower-start-turn"
			if mode == "active" {
				method = "thread-follower-steer-turn"
			}
			if len(inputs) != 1 || inputs[0]["method"] != method {
				diagnostic.fatalf(t, "serial %v wanted one %s, got %v", serial, method, inputs)
			}
			diagnostic.stage = "mail-body-privacy"
			raw, _ := json.Marshal(inputs[0])
			if strings.Contains(string(raw), "835 test private codex payload") {
				diagnostic.fatalf(t, "wake sent the mail body")
			}
			t.Logf("PASS serial=%v fake native method=%s; one input, real join accepted receipt=%d", serial, method, r.result.ID)
		})
	}
	t.Run("4_antigravity", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 13*time.Second)
		defer cancel()
		const host = "matrix-antigravity"
		client := wake835Joined(f, f.admin(t, "add", host))
		const thread = joinedWakeThread
		meta := map[string]any{antigravity.BridgeMeta: true, antigravity.ConversationMeta: thread}
		row := wake835Register(t, f, client, "matrix-antigravity", antigravity.Client, "", "", meta)
		b := wake835HostBridge(t, f, client, host, nil)
		b.antigravity = true
		b.verifyAntigravity = func(_ context.Context, th, cwd string) error {
			if th != thread || cwd == "" {
				return fmt.Errorf("unexpected fixture conversation %s in %s", th, cwd)
			}
			return nil
		}
		input := make(chan string, 4)
		b.prepareAntigravity = func(ctx context.Context, th, cwd string) (func(context.Context, string) error, error) {
			if err := b.verifyAntigravity(ctx, th, cwd); err != nil {
				return nil, err
			}
			return func(_ context.Context, text string) error { input <- text; return nil }, nil
		}
		wake835Start(t, ctx, b, client)
		probe := wake835Report(t, ctx, client, func(r wake835Receipt) bool { return r.result.Attestation != "" })
		if probe.status != 200 || !probe.result.OK {
			t.Fatalf("fixture binding was not verified through real join receipt: %v", probe)
		}
		serial := wake835Mail(t, f, sender, row["agent_id"], "835 private Antigravity test payload")
		got := waitRelayFixture(t, ctx, input, "fake Antigravity native submission")
		r := wake835Report(t, ctx, client, func(r wake835Receipt) bool { return r.result.Attestation == "" })
		if got != wakeexec.Compose("question") || !r.result.OK || r.result.NativeDelivery != "accepted" || r.status != 200 {
			t.Fatalf("native path did not accept factual wake: %q %v", got, r)
		}
		select {
		case duplicate := <-input:
			t.Fatalf("duplicate native submit %s", duplicate)
		case <-time.After(1100 * time.Millisecond):
		}
		t.Logf("PASS serial=%v fake Antigravity native submission once, real join accepted receipt=%d", serial, r.result.ID)
	})
}
