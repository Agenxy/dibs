// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

func TestNudgeUnsubmittedReceiptCanRepeatThroughMCP(t *testing.T) {
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		t.Run(version, func(t *testing.T) { nudgeUnspentCase(t, version) })
	}
}

func nudgeUnspentCase(t *testing.T, version string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DIBS_DIR", t.TempDir())
	t.Setenv("DIBS_NOTIFY", "off")
	ipc := testcodexipc.Start(t, "idle", nil)
	srv, eng := newUnspentRestartServer(t) // deliberately no configured wake route
	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		return toolCallOn(t, srv, version, name, args)
	}
	sender := call("register", map[string]any{"name": "unspent-sender", "nonce": "unspent-sender"})
	if sender["token"] == nil {
		t.Fatal("setup: sender registration failed:", sender)
	}
	mail := call("send", map[string]any{
		"token": sender["token"], "to": "queue-worker", "type": "request", "body": "unspent MCP fixture",
	})
	if mail["msg_serial"] == nil {
		t.Fatal("setup: request send failed:", mail)
	}
	read := func() map[string]any {
		return call("read_mail", map[string]any{"token": sender["token"], "msg_serial": mail["msg_serial"]})
	}
	nudge := func() map[string]any {
		return call("nudge", map[string]any{"token": sender["token"], "agent": "queue-worker"})
	}
	var before any
	nudgeAwait(t, "real held mail before missing-route nudge", func() bool {
		q, _ := read()["queue_wake"].(map[string]any)
		before = q["next_attempt_after"]
		return q["usage_wake"] == "held" && before != nil
	})
	settle := func(id any, status string) map[string]any {
		t.Helper()
		var result map[string]any
		nudgeAwait(t, "manual receipt "+status, func() bool {
			result = read()
			v, _ := result["nudge"].(map[string]any)
			return v["nudge_id"] == id && v["status"] == status
		})
		return result
	}
	first := nudge()
	if first["status"] != "check_pending" || first["nudge_id"] == nil {
		t.Fatal("setup: first check did not start:", first)
	}
	blocked := settle(first["nudge_id"], "not_attempted")
	q, _ := blocked["queue_wake"].(map[string]any)
	if q["next_attempt_after"] != before || len(ipc.Inputs()) != 0 {
		t.Errorf("missing route spent backoff or submitted input: before=%v after=%v inputs=%d", before, q, len(ipc.Inputs()))
	}
	// Retry before changing configuration: its epoch change must not conceal
	// whether a not_attempted receipt itself still reserves this failure.
	second := nudge()
	if second["status"] != "check_pending" || second["nudge_id"] == first["nudge_id"] {
		t.Fatal("unsubmitted receipt still reserves the failure:", second)
	}
	settle(second["nudge_id"], "not_attempted")
	eng.SetWakeCommands(map[string]engine.WakeCommand{"codex": {Argv: []string{
		filepath.Join(t.TempDir(), "codex"), "queue", "--thread", "{thread}", "--message", "{message}",
	}}})
	third := nudge()
	settled := settle(third["nudge_id"], "attempted")
	v, _ := settled["nudge"].(map[string]any)
	repeat := nudge()
	if v["accepted"] != true || repeat["nudge_id"] != third["nudge_id"] || len(ipc.Inputs()) != 1 {
		t.Fatalf("cleared gate did not produce exactly one reserved input: %v %v inputs=%d", v, repeat, len(ipc.Inputs()))
	}
}

// The durable report is the restart input, not a derived usage-cache setter.
// The subsequent HTTP send must reconstruct the cause from this real file.
func seedUnspentQuotaObservation(t *testing.T) []*core.Op {
	t.Helper()
	at := time.Now().UTC().Add(-10 * time.Second)
	var data bytes.Buffer
	enc := json.NewEncoder(&data)
	for _, row := range []map[string]any{
		{"type": "session_meta", "payload": map[string]string{"id": testcodexipc.Thread}},
		{"type": "event_msg", "timestamp": at.Add(-time.Second), "payload": map[string]any{"type": "task_started", "turn_id": "quota"}},
		{"type": "event_msg", "timestamp": at, "payload": map[string]any{
			"type": "task_complete", "turn_id": "quota", "last_agent_message": nil,
			"error": map[string]any{"codex_error_info": "usage_limit_exceeded", "message": "fixture quota limit"},
		}},
	} {
		if err := enc.Encode(row); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(os.Getenv("CODEX_HOME"), "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rollout-unspent-"+testcodexipc.Thread+".jsonl"), data.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	turn := harnessenv.ReadRecentWakeTurn(t.Context(), testcodexipc.Thread, time.Now()).Completed[0]
	if turn.Cause != harnessenv.CodexCauseUsageLimit {
		t.Fatal("setup: typed usage evidence missing:", turn)
	}
	return []*core.Op{
		{
			Kind: core.OpRegister, Name: "queue-worker", NewToken: "unspent-worker", SessionID: testcodexipc.Thread, V7Semantics: true,
			Agent: &core.AgentInfo{Harness: "Codex", Surface: harnessenv.ChatGPTApp},
		},
		{
			Kind: core.OpCodexTurnObserved, AgentID: "queue-worker", CodexTurnReport: &core.CodexTurnReport{
				Session: testcodexipc.Thread, Thread: testcodexipc.Thread, CompletedAt: turn.CompletedAt, Outcome: turn.Outcome, Failures: 1,
			},
		},
	}
}

func newUnspentRestartServer(t *testing.T) (*httptest.Server, *engine.Engine) {
	t.Helper()
	dir := t.TempDir()
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	journal, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"), "unspent", box)
	if err != nil {
		t.Fatal(err)
	}
	state := core.NewState("unspent", core.DefaultLimits())
	for _, op := range seedUnspentQuotaObservation(t) {
		now := time.Now()
		if _, _, err := state.Apply(op, now); err != nil {
			t.Fatal("setup: fold restart input:", err)
		}
		if err := journal.Append(state.Serial, now, op); err != nil {
			t.Fatal("setup: ledger restart input:", err)
		}
	}
	eng := engine.New(state, journal, nil)
	ctx, cancel := context.WithCancel(context.Background())
	go eng.Run(ctx)
	srv := httptest.NewServer(New(eng))
	t.Cleanup(func() { srv.Close(); cancel(); <-eng.Done(); _ = journal.Close() })
	return srv, eng
}
