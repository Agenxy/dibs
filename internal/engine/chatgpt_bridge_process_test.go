// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

func TestChatGPTContactRefreshesBridgeProcessOnce(t *testing.T) {
	const session = "01a00000-1111-7000-8000-000000000001"
	const other = "01a00000-1111-7000-8000-000000000002"
	const oldPID, replacementPID = 424200, 424201
	const oldStart, replacementStart = 1_795_000_000_123, 1_795_000_001_456
	for _, entry := range []string{"read", "check_in"} {
		t.Run(entry, func(t *testing.T) {
			prober := &startProber{started: map[int]int64{oldPID: oldStart, replacementPID: replacementStart}}
			e, ctx := newEconomyNoteEngine(t, prober)
			worker, err := e.Do(ctx, &core.Op{
				Kind: core.OpRegister, Name: "app-worker", PID: oldPID, SessionID: session,
				Agent: &core.AgentInfo{Harness: "Codex", Surface: harnessenv.ChatGPTApp},
			})
			if err != nil {
				t.Fatal(err)
			}
			token := worker["token"].(string)
			call := func(ctx context.Context, token string) error {
				if entry == "read" {
					_, err := e.InboxFor(ctx, token)
					return err
				}
				_, err := e.Do(ctx, &core.Op{Kind: core.OpAckBoard, Token: token, SessionAlias: session})
				return err
			}
			assertState := func(pid int, start int64, refreshes int) {
				t.Helper()
				if _, err := e.query(ctx, func() core.Result {
					row := e.state.Agents["app-worker"]
					if row.PID != pid || row.ProcStart != start || row.SessionID != session {
						t.Errorf("process = %d@%d, session = %s; want %d@%d / %s", row.PID, row.ProcStart, row.SessionID, pid, start, session)
					}
					ops := e.led.(*memLedger).ops
					count := 0
					replayed := core.NewState("notes", core.DefaultLimits())
					for n, op := range ops {
						if op.Kind == core.OpRefreshSessionProcess || op.ProcessRefresh {
							count++
						}
						if _, _, err := replayed.Apply(op, time.Unix(int64(n), 0)); err != nil {
							t.Errorf("replay operation %d: %v", n, err)
						}
					}
					if count != refreshes {
						t.Errorf("ledger has %d process refreshes; want %d", count, refreshes)
					}
					replay := replayed.Agents["app-worker"]
					if replay.PID != pid || replay.ProcStart != start {
						t.Errorf("replayed process = %d@%d; want %d@%d", replay.PID, replay.ProcStart, pid, start)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			process := harnessenv.SessionProcess{Session: session, PID: replacementPID, Start: replacementStart, ChatGPTBridge: true}
			observed := WithSessionProcess(ctx, process)
			if err := call(observed, "invalid-token"); err == nil {
				t.Fatal("unauthenticated call succeeded")
			}
			wrong := process
			wrong.Session = other
			if err := call(WithSessionProcess(ctx, wrong), token); err != nil {
				t.Fatal(err)
			}
			reused := process
			reused.Start--
			if err := call(WithSessionProcess(ctx, reused), token); err != nil {
				t.Fatal(err)
			}
			assertState(oldPID, oldStart, 0)
			if err := call(observed, token); err != nil {
				t.Fatal(err)
			}
			assertState(replacementPID, replacementStart, 1)
			if err := call(observed, token); err != nil {
				t.Fatal(err)
			}
			old := harnessenv.SessionProcess{Session: session, PID: oldPID, Start: oldStart, ChatGPTBridge: true}
			if err := call(WithSessionProcess(ctx, old), token); err != nil {
				t.Fatal(err)
			}
			assertState(replacementPID, replacementStart, 1)
			if _, err := e.query(ctx, func() core.Result {
				prober.started[replacementPID] = replacementStart + 1000
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			process.Start += 1000
			if err := call(WithSessionProcess(ctx, process), token); err != nil {
				t.Fatal(err)
			}
			assertState(replacementPID, replacementStart+1000, 2)
		})
	}
}
