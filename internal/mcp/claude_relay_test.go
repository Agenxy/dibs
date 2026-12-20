// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/procexec"
)

func TestClaudeRelayOptInThroughLocalDesktopBridge(t *testing.T) {
	root := t.TempDir()
	bridge := buildHeadlessBridgeFixture(t, root)
	image, err := os.ReadFile(bridge)
	if err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(root, "Claude.app", "Contents", "MacOS", "Claude")
	if err := os.MkdirAll(filepath.Dir(app), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(app, image, 0o700); err != nil {
		t.Fatal(err)
	}

	eng, replay := sessionRefreshEngine(t)
	remote := httptest.NewServer(New(eng))
	t.Cleanup(remote.Close)
	forged := toolCallWithMeta(t, remote, "register", map[string]any{
		"name": "forged", "surface": "claude-desktop", "claude_relay": true,
	}, map[string]any{SurfaceMetaKey: "claude-desktop"})
	if forged["code"] != "E_BAD_ARG" || replay().Agents["forged"] != nil {
		t.Fatalf("stated desktop metadata enabled relay: %v", forged)
	}

	socket := headlessFixtureSocket(t, eng, &engine.RequestStageTrace{}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	unknown := false
	call := func(tool string, args map[string]any) map[string]any {
		t.Helper()
		cmd := procexec.Command(ctx, app, "--child", bridge, "--rpc", socket)
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = in.Close(); _ = cmd.Wait() }()
		reader := bufio.NewReader(out)
		ready, err := reader.ReadString('\n')
		var pid int
		if _, scanErr := fmt.Sscan(ready, &pid); err != nil || scanErr != nil || pid <= 1 {
			t.Fatalf("setup: bridge readiness %q: %v / %v", ready, err, scanErr)
		}
		params := map[string]any{"name": tool, "arguments": args}
		if unknown {
			// The kernel-attested local peer is real, but its claimed birth
			// stamp cannot be verified. Misleading inherited metadata must not
			// change the desktop route when that observation is UNKNOWN.
			params["_meta"] = map[string]any{
				BridgePIDMetaKey: pid, BridgeStartMetaKey: "unavailable incarnation",
				SurfaceMetaKey: harnessenv.ChatGPTApp,
			}
		}
		if err := json.NewEncoder(in).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": params}); err != nil {
			t.Fatal(err)
		}
		var envelope struct {
			Result struct{ Content []struct{ Text string } }
		}
		if err := json.NewDecoder(reader).Decode(&envelope); err != nil || len(envelope.Result.Content) != 1 {
			t.Fatalf("%s bridge response: %v", tool, err)
		}
		var result map[string]any
		if err := json.Unmarshal([]byte(envelope.Result.Content[0].Text), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	assertState := func(want string) {
		t.Helper()
		row := replay().Agents["relay"]
		if row == nil || row.Agent.ClaudeRelay != want || row.ProcStart == 0 || row.Agent.Surface != harnessenv.ClaudeDesktop {
			t.Fatalf("relay opt-in was not replayed with local process evidence: want %s", want)
		}
	}
	reg := call("register", map[string]any{"name": "relay", "claude_relay": true})
	if reg["token"] == nil {
		t.Fatalf("register did not enroll relay: %v", reg)
	}
	assertState(core.ClaudeRelayEnabled)
	before := replay().Agents["relay"]
	unknown = true
	if res := call("update", map[string]any{"token": reg["token"], "title": "unavailable observation"}); res["ok"] != true {
		t.Fatalf("UNKNOWN observation refused an ordinary update: %v", res)
	}
	unknown = false
	assertState(core.ClaudeRelayEnabled)
	after := replay().Agents["relay"]
	if after.PID != before.PID || after.ProcStart != before.ProcStart || after.SessionID != before.SessionID ||
		after.CurrentSession != before.CurrentSession || after.Agent.HostedBy != before.Agent.HostedBy {
		t.Fatal("UNKNOWN observation changed the desktop seat's binding")
	}
	update := func(args map[string]any) {
		t.Helper()
		args["token"] = reg["token"]
		if res := call("update", args); res["ok"] != true {
			t.Fatalf("update relay: %v", res)
		}
	}
	update(map[string]any{"title": "Updated title"})
	assertState(core.ClaudeRelayEnabled)
	update(map[string]any{"claude_relay": false})
	assertState(core.ClaudeRelayDisabled)
	update(map[string]any{"claude_relay": true})
	assertState(core.ClaudeRelayEnabled)
}
