// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

// Folded registration/terminal evidence is the real restart boundary. Every
// delivery below enters through Engine.Do and every peer receipt through HookPoll.
func usageReviewRestart(t *testing.T, code, mode string, seats int, route ...bool) (usageCheckFixture, map[string]func(map[string]any)) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DIBS_DIR", t.TempDir())
	ipc := testcodexipc.Start(t, mode, nil)
	state := core.NewState("usage-review", core.DefaultLimits())
	writers := map[string]func(map[string]any){}
	at := time.Now().UTC().Add(-10 * time.Second)
	apply := func(op *core.Op) {
		t.Helper()
		if _, _, err := state.Apply(op, at); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < seats; i++ {
		id, thread := "worker", testcodexipc.Thread
		if i != 0 {
			id, thread = "worker-two", usageReviewPeerThread
		}
		apply(&core.Op{
			Kind: core.OpRegister, Name: id, NewToken: id, SessionID: thread, V7Semantics: true,
			Agent: &core.AgentInfo{Harness: "Codex", Surface: harnessenv.ChatGPTApp},
		})
		dir := filepath.Join(os.Getenv("CODEX_HOME"), "sessions")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		file, err := os.Create(filepath.Join(dir, "rollout-review-"+thread+".jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = file.Close() })
		enc := json.NewEncoder(file)
		if err := enc.Encode(map[string]any{"type": "session_meta", "payload": map[string]string{"id": thread}}); err != nil {
			t.Fatal(err)
		}
		write := func(payload map[string]any) {
			t.Helper()
			if err := enc.Encode(map[string]any{"type": "event_msg", "timestamp": time.Now().UTC(), "payload": payload}); err != nil {
				t.Fatal(err)
			}
		}
		for _, row := range []map[string]any{
			{"type": "task_started", "turn_id": "prior"},
			{
				"type": "task_complete", "turn_id": "prior", "last_agent_message": nil,
				"error": map[string]any{"codex_error_info": code, "message": "fixture failure; try again at Jan 1st, 2028 1:00 AM."},
			},
		} {
			if err := enc.Encode(map[string]any{"type": "event_msg", "timestamp": at, "payload": row}); err != nil {
				t.Fatal(err)
			}
		}
		turn := harnessenv.ReadWakeTurn(thread, time.Now()).Completed[0]
		if turn.Outcome != core.CodexTurnError || (turn.Cause == harnessenv.CodexCauseUsageLimit) != (code == "usage_limit_exceeded") {
			t.Fatalf("setup: wrong terminal evidence: %+v", turn)
		}
		apply(&core.Op{Kind: core.OpCodexTurnObserved, AgentID: id, CodexTurnReport: &core.CodexTurnReport{
			Session: thread, Thread: thread, Outcome: turn.Outcome, CompletedAt: turn.CompletedAt, Failures: 1,
		}})
		writers[id] = write
	}
	apply(&core.Op{Kind: core.OpRegister, Name: "sender", NewToken: "sender", V7Semantics: true})
	e := New(state, &memLedger{}, deadProber{})
	e.SetHumanNotifier(noContactDesktop{})
	if len(route) == 0 || route[0] {
		e.SetWakeCommands(map[string]WakeCommand{"codex": {Argv: []string{
			filepath.Join(t.TempDir(), "codex"), "queue", "--thread", "{thread}", "--message", "{message}",
		}}})
	}
	ctx, cancel := context.WithCancel(context.Background())
	go e.Run(ctx)
	t.Cleanup(func() { cancel(); <-e.Done() })
	f := usageCheckFixture{acceptedContactFixture: &acceptedContactFixture{e, ctx, ipc, "worker", "sender"}, write: writers["worker"]}
	return f, writers
}

const usageReviewPeerThread = "8c3f0a11-2b44-4d90-9e57-1f2a3b4c5d6e"

func TestUsageOrdinaryErrorKeepsOrdinaryDeliveryAndRetry(t *testing.T) {
	f, _ := usageReviewRestart(t, "internal_server_error", "no-owner", 1)
	id := usageReviewSend(t, f, f.sender)
	deadline := time.Now().Add(3 * time.Second)
	for {
		r, err := f.e.query(f.ctx, func() core.Result {
			f.e.wakers.mu.Lock()
			defer f.e.wakers.mu.Unlock()
			return core.Result{"done": f.e.wakers.attempts["worker"] > 0 && !f.e.wakers.running["worker"], "retry": f.e.wakers.deferred["worker"] != nil}
		})
		if err != nil {
			t.Fatal(err)
		}
		if r["done"] == true {
			read, err := f.e.ReadMail(f.ctx, f.sender, id, false)
			if err != nil || r["retry"] != true || strings.Contains(fmt.Sprint(read["queue_wake"]), "usage-limit") {
				t.Fatalf("ordinary error lost normal retry or gained usage wording: %v %v %v", r, read, err)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("ordinary failed attempt never settled")
		}
		<-time.After(10 * time.Millisecond)
	}
}

func TestUsagePeerStopReconsidersAtMostOneDueSeat(t *testing.T) {
	f, _ := usageReviewRestart(t, "usage_limit_exceeded", "idle", 2)
	for _, id := range []string{"worker", "worker-two"} {
		r := f.senderWakeOp(t, &core.Op{Kind: core.OpSendMessage, Token: f.sender, To: id, MsgType: core.MsgRequest, Body: "held without later mail"})
		serial := r["msg_serial"].(uint64)
		deadline := time.Now().Add(3 * time.Second)
		for {
			v, err := f.e.query(f.ctx, func() core.Result {
				return f.e.senderWakeView(f.e.state.Agents[id], f.e.state.Messages[serial], time.Now())
			})
			if err != nil {
				t.Fatal(err)
			}
			if v["usage_wake"] == "held" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("setup: held seat did not settle")
			}
			<-time.After(10 * time.Millisecond)
		}
	}
	if len(f.ipc.Inputs()) != 0 {
		t.Fatal("setup: held seats already received input")
	}
	peer := "9c3f0a11-2b44-4d90-9e57-1f2a3b4c5d6e"
	f.senderWakeOp(t, &core.Op{
		Kind: core.OpRegister, Name: "witness", SessionID: peer,
		Agent: &core.AgentInfo{Harness: "Codex", Surface: harnessenv.ChatGPTApp},
	})
	_, err := f.e.query(f.ctx, func() core.Result {
		for _, id := range []string{"worker", "worker-two"} {
			f.e.currentUsageWake(f.e.state.Agents[id]).after = time.Now().Add(-time.Second)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= 2; n++ {
		if _, err := f.e.HookPoll(f.ctx, peer, "Stop", "", true, true); err != nil {
			t.Fatal(err)
		}
		awaitNative(t, f.ipc, n)
		waitAllWakesDone(t, f.e)
		if got := len(f.ipc.Inputs()); got != n {
			t.Fatalf("one Stop receipt woke %d seats, want cumulative %d", got, n)
		}
	}
}
