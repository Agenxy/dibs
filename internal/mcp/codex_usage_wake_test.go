// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

// Both protocol versions enter the real HTTP tools/call surface. The sender
// receives an unsolicited harness-socket digest before any inbox/read call.
func TestUsageLimitSendAndSettledOutcomeThroughMCP(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("measured desktop delivery uses Unix sockets")
	}
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		t.Run(version, func(t *testing.T) { usageLimitMCPCase(t, version) })
	}
}

func usageLimitMCPCase(t *testing.T, version string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DIBS_DIR", t.TempDir())
	wire := usageSenderSocket(t, home)
	ipc := testcodexipc.Start(t, "idle", nil)
	srv, eng, _ := newServerWithEngine(t)
	eng.SetWakeCommands(map[string]engine.WakeCommand{"codex": {Argv: []string{
		filepath.Join(t.TempDir(), "codex"), "queue", "--thread", "{thread}", "--message", "{message}",
	}}})
	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		out := rpc(t, srv, version, "tools/call", map[string]any{"name": name, "arguments": args})
		result, ok := out["result"].(map[string]any)
		if !ok || result["isError"] == true {
			t.Fatalf("%s: %v", name, out)
		}
		var value map[string]any
		if err := json.Unmarshal([]byte(result["content"].([]any)[0].(map[string]any)["text"].(string)), &value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	registerObservationAppWorker(t, srv, eng, testcodexipc.Thread, home)
	sender := call("register", map[string]any{"name": "usage-sender", "nonce": "usage-sender-nonce", "harness": "Claude Code", "session_id": usageSenderSession, "cwd": home})
	if _, err := eng.GrantRole(context.Background(), "usage-sender", core.RoleCoordinator); err != nil {
		t.Fatal(err)
	}
	call("check_in", map[string]any{"token": sender["token"]})
	send := func() map[string]any {
		return call("send", map[string]any{"token": sender["token"], "to": "queue-worker", "type": "request", "body": "private usage fixture"})
	}
	send()
	deadline := time.Now().Add(3 * time.Second)
	for len(ipc.Inputs()) != 1 {
		if time.Now().After(deadline) {
			t.Fatal("setup: first send never reached native app")
		}
		<-time.After(10 * time.Millisecond)
	}
	dir := filepath.Join(os.Getenv("CODEX_HOME"), "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(dir, "rollout-mcp-usage-"+testcodexipc.Thread+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	enc := json.NewEncoder(file)
	for _, row := range []map[string]any{
		{"type": "session_meta", "payload": map[string]string{"id": testcodexipc.Thread}},
		{"type": "event_msg", "timestamp": time.Now().UTC(), "payload": map[string]any{"type": "task_started", "turn_id": "limited"}},
		{"type": "event_msg", "timestamp": time.Now().UTC(), "payload": map[string]any{
			"type": "task_complete", "turn_id": "limited", "last_agent_message": nil,
			"error": map[string]any{"codex_error_info": "usage_limit_exceeded", "message": "try again at Jan 1st, 2028 1:00 AM."},
		}},
	} {
		if err := enc.Encode(row); err != nil {
			t.Fatal(err)
		}
	}
	deadline = time.Now().Add(3 * time.Second)
	for {
		board, err := eng.Board(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		ready := false
		for _, row := range board["agents"].([]map[string]any) {
			if row["id"] == "queue-worker" {
				q, _ := row["queue_wake"].(core.Result)
				ready = q["cause"] == "usage_limit"
			}
		}
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("setup: rollout usage-limit cause not observed")
		}
		<-time.After(10 * time.Millisecond)
	}
	first := send()
	q, _ := first["queue_wake"].(map[string]any)
	if q["usage_wake"] != "check_pending" || q["scope"] != "message" || q["cause"] != "usage_limit" || q["usage_limit_at"] == nil || q["stated_reset_at"] == nil || q["native_delivery"] != nil {
		t.Fatalf("HTTP send hides usage evidence or borrows earlier acceptance: %v", first)
	}
	second := send()
	// The receiver was neither polled nor contacted by this test. These bytes
	// must be emitted by settling the background usage checks themselves.
	select {
	case text := <-wire:
		for _, part := range []string{"wake held", "another delivery event", "#" + strconv.FormatUint(uint64(first["msg_serial"].(float64)), 10), "#" + strconv.FormatUint(uint64(second["msg_serial"].(float64)), 10)} {
			if !strings.Contains(text, part) {
				t.Fatalf("HTTP sender did not receive settled cohort %q: %s", part, text)
			}
		}
	case <-time.After(3 * time.Second):
		t.Fatal("HTTP sender received no unsolicited settled outcome")
	}
	read := call("read_mail", map[string]any{"token": sender["token"], "msg_serial": first["msg_serial"]})
	q, _ = read["queue_wake"].(map[string]any)
	if q["usage_wake"] != "held" || q["requires_event"] != true || q["next_attempt_after"] == nil {
		t.Fatalf("read_mail loses settled outcome: %v", read)
	}
	diag := call("diagnose_wake", map[string]any{"token": sender["token"], "agent": "queue-worker"})
	d, _ := diag["last_queue_observation"].(map[string]any)
	if d["usage_wake"] != q["usage_wake"] || d["next_attempt_after"] != q["next_attempt_after"] {
		t.Fatalf("diagnose disagrees with message receipt: %v vs %v", diag, read)
	}
	if got := len(ipc.Inputs()); got != 1 {
		t.Fatalf("held HTTP messages reached app: %d", got)
	}
}

const usageSenderSession = "8c3f0a11-2b44-4d90-9e57-1f2a3b4c5d6e"

func usageSenderSocket(t *testing.T, home string) <-chan string {
	t.Helper()
	dir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	pid := strconv.Itoa(os.Getpid())
	for name, value := range map[string]any{
		pid + "." + strings.Repeat("b", 64) + ".key": map[string]string{"peerToken": strings.Repeat("a", 32)},
		pid + ".json": map[string]any{"sessionId": usageSenderSession, "cwd": home},
	} {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run, err := os.MkdirTemp("/tmp", "d922-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(run) })
	t.Setenv("XDG_RUNTIME_DIR", run)
	if err := os.Mkdir(filepath.Join(run, "cc-socks"), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", filepath.Join(run, "cc-socks", pid+".sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	wire := make(chan string, 16)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
			raw, _ := io.ReadAll(conn)
			_ = conn.Close()
			select {
			case wire <- string(raw):
			case <-t.Context().Done():
				return
			}
		}
	}()
	return wire
}
