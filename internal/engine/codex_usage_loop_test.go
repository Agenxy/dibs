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

// Receipt news is mail too. Two capped senders must not turn each other's
// unchanged delivery outcome into an endless exchange of recovery attempts.
func TestTwoUsageHeldAgentsDoNotBounceOutcomeWakes(t *testing.T) {
	for _, missing := range []bool{false, true} {
		name := "positive-evidence"
		if missing {
			name = "missing-evidence"
		}
		t.Run(name, func(t *testing.T) { twoUsageHeldAgents(t, missing) })
	}
}

func twoUsageHeldAgents(t *testing.T, missing bool) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DIBS_DIR", t.TempDir())
	// Both fallback attempts fail locally, without starting any process. This
	// catches a loop even when neither adapter can mark its mail as offered.
	ipc := testcodexipc.Start(t, "no-owner", nil)
	state := core.NewState("usage-loop", core.DefaultLimits())
	paths := map[string]string{}
	for id, thread := range map[string]string{"alpha": testcodexipc.Thread, "beta": "8c3f0a11-2b44-4d90-9e57-1f2a3b4c5d6e"} {
		at := time.Now().UTC().Add(-10 * time.Second)
		apply := func(op *core.Op) {
			t.Helper()
			if _, _, err := state.Apply(op, at); err != nil {
				t.Fatal(err)
			}
		}
		apply(&core.Op{
			Kind: core.OpRegister, Name: id, NewToken: id, SessionID: thread, V7Semantics: true,
			Agent: &core.AgentInfo{Harness: "Codex", Surface: harnessenv.ChatGPTApp},
		})
		dir := filepath.Join(os.Getenv("CODEX_HOME"), "sessions")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "rollout-pair-"+thread+".jsonl")
		paths[id] = path
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		enc := json.NewEncoder(file)
		encode := func(row map[string]any) {
			t.Helper()
			if err := enc.Encode(row); err != nil {
				t.Fatal(err)
			}
		}
		encode(map[string]any{"type": "session_meta", "payload": map[string]string{"id": thread}})
		for i := 0; i < core.CodexTurnFailureThreshold; i++ {
			turn := "failure-" + time.Duration(i).String()
			encode(map[string]any{"type": "event_msg", "timestamp": at, "payload": map[string]any{"type": "task_started", "turn_id": turn}})
			at = at.Add(time.Second)
			encode(map[string]any{"type": "event_msg", "timestamp": at, "payload": map[string]any{
				"type": "task_complete", "turn_id": turn, "last_agent_message": nil,
				"error": map[string]any{"codex_error_info": "usage_limit_exceeded", "message": "try again at Jan 1st, 2028 1:00 AM."},
			}})
			if i+1 < core.CodexTurnFailureThreshold {
				at = at.Add(time.Second)
			}
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		apply(&core.Op{Kind: core.OpCodexTurnObserved, AgentID: id, CodexTurnReport: &core.CodexTurnReport{
			Session: thread, Thread: thread, CompletedAt: at, Outcome: core.CodexTurnError, Failures: core.CodexTurnFailureThreshold,
		}})
	}
	e := New(state, &memLedger{}, deadProber{})
	e.SetHumanNotifier(noContactDesktop{})
	e.SetWakeCommands(map[string]WakeCommand{"codex": {Argv: []string{
		filepath.Join(t.TempDir(), "codex"), "queue", "--thread", "{thread}", "--message", "{message}",
	}}})
	ctx, cancel := context.WithCancel(context.Background())
	go e.Run(ctx)
	t.Cleanup(func() { cancel(); <-e.Done() })
	send := func(from, to string) {
		t.Helper()
		if _, err := e.Do(ctx, &core.Op{Kind: core.OpSendMessage, Token: from, To: to, MsgType: core.MsgRequest, Body: "peer work"}); err != nil {
			t.Fatal(err)
		}
	}
	send("alpha", "beta")
	send("beta", "alpha")
	settled := func(held bool) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for {
			v, err := e.query(ctx, func() core.Result {
				ready := true
				for _, id := range []string{"alpha", "beta"} {
					u := e.currentUsageWake(e.state.Agents[id])
					if u == nil || u.checking || u.view == nil {
						ready = false
						continue
					}
					if held && u.view["usage_wake"] != "held" {
						ready = false
					}
				}
				e.wakers.mu.Lock()
				defer e.wakers.mu.Unlock()
				if e.wakers.deferred["alpha"] != nil || e.wakers.deferred["beta"] != nil {
					return core.Result{"timer": true}
				}
				if e.wakers.attempts["alpha"] > 2 || e.wakers.attempts["beta"] > 2 {
					return core.Result{"loop": true}
				}
				return core.Result{"ready": ready && !e.wakers.running["alpha"] && !e.wakers.running["beta"]}
			})
			if err != nil || v["loop"] == true || v["timer"] == true {
				t.Fatalf("two held agents repeated unchanged outcome attempts: %v %v", v, err)
			}
			if v["ready"] == true {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("two held agents did not settle")
			}
			<-time.After(10 * time.Millisecond)
		}
	}
	settled(true)
	if got := len(ipc.Inputs()); got != 0 {
		t.Fatalf("positive held evidence submitted app input: %d", got)
	}
	if missing {
		for _, path := range paths {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
		send("alpha", "beta")
		send("beta", "alpha")
		settled(false)
	}
}
