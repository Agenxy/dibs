// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
)

func TestBoardClockDoesNotAppendBeforeLastRecordedOperation(t *testing.T) {
	e, path, last, _ := clockReplayFixture(t)
	e.boot(last.Add(-42 * time.Minute))
	_, err := e.applyAndLedger(&core.Op{
		Kind: core.OpSendMessage, Token: "clock-sender-token", To: "recipient",
		MsgType: core.MsgQuestion, Body: "sent before the wall clock caught up",
	}, last.Add(-41*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var line ledger.Line
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatal(err)
		}
		if line.S > 3 && line.T.Before(last) {
			t.Fatalf("operation %d was appended at %s, before durable time %s", line.S, line.T, last)
		}
	}
}

func TestBoardClockDefersExpiryWhileBootClockIsUntrusted(t *testing.T) {
	e, _, last, serial := clockReplayFixture(t)
	e.boot(last.Add(-42 * time.Minute))
	e.sweep(last.Add(8 * 24 * time.Hour))
	got := e.state.Messages[serial]
	if got == nil || got.State != core.MsgStatePending {
		t.Fatalf("the forward jump expired or removed a pending question: %+v", got)
	}
	if e.state.Agents["recipient"].Status != core.StatusActive {
		t.Fatal("the forward jump advanced the recipient's lifecycle")
	}
}

func clockReplayFixture(t *testing.T) (*Engine, string, time.Time, uint64) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "ledger.jsonl")
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	open := func() *ledger.Ledger {
		t.Helper()
		led, err := ledger.Open(path, "clock-fixture", box)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = led.Close() })
		return led
	}
	led := open()
	limits := core.DefaultLimits()
	last := time.Date(2026, 12, 30, 18, 50, 42, 0, time.UTC)
	st := core.NewState("clock-fixture", limits)
	for _, op := range []*core.Op{
		{Kind: core.OpRegister, Name: "sender", NewToken: "clock-sender-token"},
		{Kind: core.OpRegister, Name: "recipient", NewToken: "clock-recipient-token"},
		{Kind: core.OpSendMessage, AgentID: "sender", To: "recipient", MsgType: core.MsgQuestion, Body: "pending clock fixture"},
	} {
		if _, _, err := st.Apply(op, last); err != nil {
			t.Fatal(err)
		}
		if err := led.Append(st.Serial, last, op); err != nil {
			t.Fatal(err)
		}
	}
	if err := led.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := open()
	replayed := core.NewState("clock-fixture", limits)
	if n, err := reopened.Replay(replayed); n != 3 || err != nil {
		t.Fatalf("setup: replayed %d records, error %v", n, err)
	}
	return New(replayed, reopened, nil), path, last, st.Serial
}
