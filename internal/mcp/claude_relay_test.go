// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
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
	call := func(tool string, args map[string]any) map[string]any {
		t.Helper()
		req, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
			"name": tool, "arguments": args,
		}})
		if err != nil {
			t.Fatal(err)
		}
		cmd := procexec.Command(ctx, app, "--child", bridge, "--rpc", socket)
		cmd.Stdin = strings.NewReader(string(req) + "\n")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("Claude Desktop bridge: %v", err)
		}
		reader := bufio.NewReader(strings.NewReader(string(out)))
		if _, err := reader.ReadString('\n'); err != nil {
			t.Fatal("setup: bridge readiness:", err)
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
		if row == nil || row.Agent.ClaudeRelay != want || row.ProcStart == 0 {
			t.Fatalf("relay opt-in was not replayed with local process evidence: want %s", want)
		}
	}
	reg := call("register", map[string]any{"name": "relay", "claude_relay": true})
	if reg["token"] == nil {
		t.Fatalf("register did not enroll relay: %v", reg)
	}
	assertState(core.ClaudeRelayEnabled)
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
