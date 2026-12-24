// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

func TestUsageFirstAcceptedFailureOpensAndRecoversEpisode(t *testing.T) {
	for _, mode := range []string{"live", "restart", "restart-missing"} {
		t.Run(mode, func(t *testing.T) { usageInitialFailure(t, mode) })
	}
}

func usageInitialFailure(t *testing.T, mode string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DIBS_DIR", t.TempDir())
	ipc := testcodexipc.Start(t, "sequence", nil)
	binary := filepath.Join(t.TempDir(), "codex")
	e, ctx, cancel, sender := shutdownWakeEngine(t, binary, 0)
	e.SetHumanNotifier(noContactDesktop{})
	f := usageCheckFixture{acceptedContactFixture: &acceptedContactFixture{e: e, ctx: ctx, ipc: ipc, sender: sender}}
	id, _ := f.send(t, core.MsgRequest, 1)
	v, err := e.query(ctx, func() core.Result {
		return core.Result{"empty": e.currentUsageWake(e.state.Agents["worker"]) == nil && e.codexTurnReport(e.state.Agents["worker"]) == nil}
	})
	if err != nil || v["empty"] != true {
		t.Fatalf("setup: first input already had an episode: %v %v", v, err)
	}
	dir := filepath.Join(os.Getenv("CODEX_HOME"), "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-first-"+testcodexipc.Thread+".jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	enc := json.NewEncoder(file)
	if err := enc.Encode(map[string]any{"type": "session_meta", "payload": map[string]string{"id": testcodexipc.Thread}}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []map[string]any{
		{"type": "task_started", "turn_id": "turn-1"},
		{
			"type": "task_complete", "turn_id": "turn-1", "last_agent_message": nil,
			"error": map[string]any{"codex_error_info": "usage_limit_exceeded", "message": "try again at Jan 1st, 2028 1:00 AM."},
		},
	} {
		if err := enc.Encode(map[string]any{"type": "event_msg", "timestamp": time.Now().UTC(), "payload": p}); err != nil {
			t.Fatal(err)
		}
	}
	waitUsageReceipt(t, f, id, "held")
	if usageReviewNotices(t, f, "sender")[id].IsZero() {
		t.Fatal("first failure did not notify the sender of its held episode")
	}
	if mode != "live" {
		var state *core.State
		fold, err := e.query(ctx, func() core.Result {
			state = core.NewState("wake-shutdown", core.DefaultLimits())
			for _, op := range e.led.(*memLedger).ops {
				if _, _, err := state.Apply(op, time.Now()); err != nil {
					return core.Result{"error": err}
				}
			}
			return nil
		})
		if err != nil || fold["error"] != nil || state == nil || state.Messages[id] == nil {
			t.Fatalf("setup: restart fold failed: %v %v", fold, err)
		}
		cancel()
		<-e.Done()
		if mode == "restart-missing" {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
		e = New(state, &memLedger{}, deadProber{})
		e.SetHumanNotifier(noContactDesktop{})
		e.SetWakeCommands(map[string]WakeCommand{"codex": {Argv: []string{binary, "queue", "--thread", "{thread}", "--message", "{message}"}}})
		ctx, cancel = context.WithCancel(context.Background())
		go e.Run(ctx)
		t.Cleanup(func() { cancel(); <-e.Done() })
		f.e, f.ctx = e, ctx
		if mode == "restart-missing" {
			awaitNative(t, ipc, 2)
			waitAllWakesDone(t, e)
			return
		}
		waitUsageReceipt(t, f, id, "held")
	}
	usageReviewAge(t, f, "worker")
	peer := usageReviewPeerThread
	f.senderWakeOp(t, &core.Op{
		Kind: core.OpRegister, Name: "witness", SessionID: peer,
		Agent: &core.AgentInfo{Harness: "Codex", Surface: harnessenv.ChatGPTApp},
	})
	if _, err := e.HookPoll(ctx, peer, "Stop", "", true, true); err != nil {
		t.Fatal(err)
	}
	awaitNative(t, ipc, 2)
	waitAllWakesDone(t, e)
}
