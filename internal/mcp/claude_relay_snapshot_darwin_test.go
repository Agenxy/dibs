// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/procexec"
)

// Invoked by the actual-native-boundary overlay in cmd/dibs. The positive
// Desktop relay control remains unchanged in claude_relay_test.go.
func TestClaudeRelayNativeSnapshotUnavailable(t *testing.T) {
	if os.Getenv("DIBS_TEST_SNAPSHOT_MODE") != "relay" {
		return
	}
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
	trace := &engine.RequestStageTrace{}
	requestDone := make(chan struct{})
	socket := headlessFixtureSocket(t, eng, trace, requestDone)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"register",` +
		`"arguments":{"name":"snapshot-relay","claude_relay":true}}}`
	cmd := procexec.Command(ctx, app, "--child", bridge, "--rpc", socket)
	cmd.Stderr = os.Stderr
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
	stopPipes := context.AfterFunc(ctx, func() {
		_ = in.Close()
		_ = out.Close()
	})
	defer func() {
		defer stopPipes()
		_ = in.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("Desktop fixture did not exit within the 5s budget: %v", err)
		}
	}()
	reader := bufio.NewReader(out)
	ready, err := reader.ReadString('\n')
	var pid int
	if _, scanErr := fmt.Sscan(ready, &pid); err != nil || scanErr != nil || pid <= 1 {
		t.Fatalf("setup: invalid Desktop fixture readiness %q: %v / %v", ready, err, scanErr)
	}
	// Time the RPC across the live transport after the peer is ready. Process
	// launch and exit still share the enclosing deadline.
	trace.Reset()
	started := time.Now()
	if _, err := fmt.Fprintln(in, req); err != nil {
		t.Fatal(err)
	}
	reply, err := readHeadlessFixtureReply(reader, trace)
	if err != nil {
		t.Fatalf("native UNKNOWN failed to reply within the 5s budget: %v (%s)", err, trace)
	}
	elapsed := time.Since(started)
	var envelope struct {
		Result struct{ Content []struct{ Text string } }
	}
	if err := json.Unmarshal(reply, &envelope); err != nil || len(envelope.Result.Content) != 1 {
		t.Fatalf("relay response was not a complete MCP reply: %v", err)
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(envelope.Result.Content[0].Text), &result); err != nil {
		t.Fatal(err)
	}
	hint, _ := result["hint"].(string)
	if result["code"] != "E_BAD_ARG" || !strings.Contains(hint, "Claude Desktop") || result["token"] != nil {
		t.Fatalf("UNKNOWN native evidence did not deny authority with a hint: %v", result)
	}
	if replay().Agents["snapshot-relay"] != nil {
		t.Fatal("denied relay registration mutated the replayable board")
	}
	if elapsed > 1800*time.Millisecond {
		t.Errorf("relay RPC exceeded its 1.8s reply limit: %s (%s)", elapsed, trace)
	}
	// A line on the client pipe can arrive just before ServeHTTP returns.
	// Wait for the real handler boundary before checking the probe receipt.
	select {
	case <-requestDone:
	case <-ctx.Done():
		t.Fatal("setup: relay fixture did not observe the HTTP handler return")
	}
	t.Logf("real Desktop relay denied UNKNOWN with a hint after %s (%s)", elapsed, trace)
}
