// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

// A sender, not a coordinator, enters through HTTP after a real accepted
// input fails. No private backoff setter, second message or Stop buys this
// attempt. Both supported protocol paths must carry the same contract.
func TestNudgeHeldUsageThroughMCP(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("native app fixture uses Unix sockets")
	}
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		t.Run(version, func(t *testing.T) { nudgeHeldUsageCase(t, version) })
	}
}

func nudgeHeldUsageCase(t *testing.T, version string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DIBS_DIR", t.TempDir())
	wire := usageSenderSocket(t, home)
	var blocked atomic.Bool
	release := make(chan struct{})
	var released sync.Once
	ipc := testcodexipc.Start(t, "sequence", func() {
		if blocked.Load() {
			<-release
		}
	})
	srv, eng, _ := newServerWithEngine(t)
	t.Cleanup(func() { released.Do(func() { close(release) }) })
	eng.SetWakeCommands(map[string]engine.WakeCommand{"codex": {Argv: []string{
		filepath.Join(t.TempDir(), "codex"), "queue", "--thread", "{thread}", "--message", "{message}",
	}}})
	registerObservationAppWorker(t, srv, eng, testcodexipc.Thread, home)
	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		return toolCallOn(t, srv, version, name, args)
	}
	sender := call("register", map[string]any{
		"name": "nudge-sender", "nonce": "nudge-sender", "harness": "Claude Code",
		"session_id": usageSenderSession, "cwd": home,
	})
	other := call("register", map[string]any{"name": "nudge-unrelated", "nonce": "nudge-unrelated"})
	if sender["token"] == nil || other["token"] == nil {
		t.Fatal("setup: both callers must register")
	}
	mail := call("send", map[string]any{
		"token": sender["token"], "to": "queue-worker", "type": "request", "body": "nudge fixture",
	})
	if mail["msg_serial"] == nil {
		t.Fatal("setup: send refused:", mail)
	}
	nudgeAwait(t, "first native input", func() bool { return len(ipc.Inputs()) == 1 })
	// The app has the input before the daemon has recorded its acceptance. A
	// nudge in that gap offers nothing, says so, and leaves the next one free.
	nudgeAwait(t, "recorded acceptance of the first input", func() bool {
		return nudgeWorkerWake(t, eng)["native_delivery"] == "accepted"
	})
	dir := filepath.Join(os.Getenv("CODEX_HOME"), "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(dir, "rollout-nudge-"+testcodexipc.Thread+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	enc := json.NewEncoder(file)
	if err := enc.Encode(map[string]any{
		"type": "session_meta", "payload": map[string]string{"id": testcodexipc.Thread},
	}); err != nil {
		t.Fatal(err)
	}
	limited := func(turn string) {
		t.Helper()
		for _, row := range []map[string]any{
			{"type": "event_msg", "timestamp": time.Now().UTC(), "payload": map[string]any{
				"type": "task_started", "turn_id": turn,
			}},
			{"type": "event_msg", "timestamp": time.Now().UTC(), "payload": map[string]any{
				"type": "task_complete", "turn_id": turn, "last_agent_message": nil,
				"error": map[string]any{"codex_error_info": "usage_limit_exceeded", "message": "try again at Jan 1st, 2028 1:00 AM."},
			}},
		} {
			if err := enc.Encode(row); err != nil {
				t.Fatal(err)
			}
		}
		nudgeAwait(t, "held unread request", func() bool {
			return nudgeWorkerWake(t, eng)["usage_wake"] == "held"
		})
	}
	limited("turn-1")
	select {
	case text := <-wire:
		if !strings.Contains(text, "wake held") {
			t.Fatal("setup: first unsolicited notice was not the hold:", text)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("setup: initial usage hold did not reach sender socket")
	}
	// Receiving bytes does not prove the harness dequeued them. Enter its real
	// new-turn hook before asking for another notice; otherwise socket delivery
	// correctly coalesces the outcome behind that still-queued first offer.
	started := call("hook_poll", map[string]any{
		"session_id": usageSenderSession, "event": "UserPromptSubmit", "cwd": home,
	})
	if !mentions(started, "nudge-sender") {
		t.Fatal("setup: the sender's new-turn hook did not resolve to its own seat:", started)
	}
	call("check_in", map[string]any{"token": sender["token"]})
	blocked.Store(true)
	// First prove the requested positive door. Unchanged production must fail
	// here because it cannot nudge this held mail, not because setup was bad.
	first := call("nudge", map[string]any{"token": sender["token"], "agent": "queue-worker"})
	id, _ := first["nudge_id"].(string)
	if id == "" || first["status"] != "check_pending" {
		t.Fatal("held-mail nudge did not return its asynchronous receipt:", first)
	}
	if got := call("nudge", map[string]any{"token": other["token"], "agent": "queue-worker"}); got["code"] != "E_NUDGE_FORBIDDEN" {
		t.Fatal("unrelated caller gained a nudge:", got)
	}
	// The same failure remains current even if the first adapter is quick.
	// Concurrent calls must return the same receipt, not each buy an input.
	replies := make(chan map[string]any, 2)
	for range 2 {
		go func() { replies <- call("nudge", map[string]any{"token": sender["token"], "agent": "queue-worker"}) }()
	}
	for range 2 {
		if got := <-replies; got["nudge_id"] != id {
			t.Fatal("concurrent nudge spent another reservation:", got)
		}
	}
	if len(ipc.Inputs()) != 1 {
		t.Fatal("setup: the adapter barrier did not keep concurrent calls in flight")
	}
	blocked.Store(false)
	released.Do(func() { close(release) })
	nudgeAwait(t, "one extra input inside backoff", func() bool { return len(ipc.Inputs()) == 2 })
	select {
	case text := <-wire:
		if strings.Count(text, "Nudge "+id+":") != 1 {
			t.Fatal("caller got no unique unsolicited nudge outcome:", text)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("caller got no unsolicited outcome before inbox")
	}
	nudgeAwait(t, "settled nudge receipt", func() bool {
		got := call("nudge", map[string]any{"token": sender["token"], "agent": "queue-worker"})
		return got["nudge_id"] == id && got["status"] == "attempted" && got["accepted"] == true
	})
	lead := call("register", map[string]any{"name": "nudge-lead", "nonce": "nudge-lead"})
	if _, err := eng.GrantRole(context.Background(), "nudge-lead", core.RoleCoordinator); err != nil {
		t.Fatal("setup: grant coordinator:", err)
	}
	read := call("read_mail", map[string]any{"token": sender["token"], "msg_serial": mail["msg_serial"]})
	diag := call("diagnose_wake", map[string]any{"token": lead["token"], "agent": "queue-worker"})
	for name, raw := range map[string]any{"read_mail": read["nudge"], "diagnose_wake": diag["last_nudge"]} {
		v, _ := raw.(map[string]any)
		if v["nudge_id"] != id || v["status"] != "attempted" || v["accepted"] != true || v["scope"] != "agent" {
			t.Errorf("%s lost current agent-scoped manual receipt: %v", name, v)
		}
	}
	news := call("inbox", map[string]any{"token": sender["token"]})
	raw, err := json.Marshal(news)
	if err != nil || strings.Count(string(raw), "Nudge "+id+":") != 1 {
		t.Fatalf("caller must get one settled outcome, not a duplicate sender notice: %s (%v)", raw, err)
	}
	if len(ipc.Inputs()) != 2 {
		t.Fatal("repeat nudge started a third input")
	}
	limited("turn-2")
	next := call("nudge", map[string]any{"token": sender["token"], "agent": "queue-worker"})
	if next["nudge_id"] == id || next["status"] != "check_pending" {
		t.Fatal("a fresh observed failure did not allow a new nudge:", next)
	}
	nudgeAwait(t, "fresh-failure nudge input", func() bool { return len(ipc.Inputs()) == 3 })
	eng.SetWakePolicy(engine.WakeNone)
	quiet := call("nudge", map[string]any{"token": lead["token"], "agent": "queue-worker"})
	if quiet["code"] != "E_NO_WAKE_MAIL" || len(ipc.Inputs()) != 3 {
		t.Fatal("nudge bypassed operator wake policy:", quiet)
	}
	eng.SetWakePolicy(engine.WakeAll)
	for _, payload := range []map[string]any{
		{"type": "task_started", "turn_id": "turn-3"},
		{
			"type": "task_complete", "turn_id": "turn-3", "last_agent_message": nil,
			"error": map[string]any{"codex_error_info": "cyber_policy", "message": "fixture refusal"},
		},
	} {
		if err := enc.Encode(map[string]any{"type": "event_msg", "timestamp": time.Now().UTC(), "payload": payload}); err != nil {
			t.Fatal(err)
		}
	}
	nudgeAwait(t, "model-refusal evidence", func() bool {
		got := call("nudge", map[string]any{"token": lead["token"], "agent": "queue-worker"})
		return got["code"] == "E_NO_USAGE_HOLD"
	})
	refused := call("nudge", map[string]any{"token": lead["token"], "agent": "queue-worker"})
	if refused["code"] != "E_NO_USAGE_HOLD" || len(ipc.Inputs()) != 3 {
		t.Fatal("nudge bypassed model refusal:", refused)
	}
}

func nudgeWorkerWake(t *testing.T, eng *engine.Engine) core.Result {
	t.Helper()
	board, err := eng.Board(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range board["agents"].([]map[string]any) {
		if row["id"] == "queue-worker" {
			q, _ := row["queue_wake"].(core.Result)
			return q
		}
	}
	return nil
}

func nudgeAwait(t *testing.T, stage string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatal("nudge fixture timed out at", stage)
		}
		<-time.After(10 * time.Millisecond)
	}
}
