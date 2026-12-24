// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

func usageReviewAge(t *testing.T, f usageCheckFixture, ids ...string) {
	t.Helper()
	r, err := f.e.query(f.ctx, func() core.Result {
		for _, id := range ids {
			u := f.e.currentUsageWake(f.e.state.Agents[id])
			if u == nil || u.view["usage_wake"] != "held" {
				return core.Result{"invalid": id}
			}
			u.after = time.Now().Add(-time.Second)
		}
		return nil
	})
	if err != nil || r["invalid"] != nil {
		t.Fatalf("setup: held boundary absent: %v %v", r, err)
	}
}

func usageReviewIdle(t *testing.T, f usageCheckFixture) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		v, err := f.e.query(f.ctx, func() core.Result {
			for _, u := range f.e.codexUsageWakes {
				if u.checking || u.view["usage_wake"] == "attempt_pending" {
					return core.Result{"pending": true}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if v["pending"] != true {
			waitAllWakesDone(t, f.e)
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("usage checks did not settle")
		}
		<-time.After(10 * time.Millisecond)
	}
}

func TestUsageOtherHostOrHarnessStopCannotFundProbe(t *testing.T) {
	for _, mode := range []string{"foreign-host", "other-harness"} {
		t.Run(mode, func(t *testing.T) {
			f, _ := usageReviewRestart(t, "usage_limit_exceeded", "idle", 1)
			id := usageReviewSend(t, f, f.sender)
			waitUsageReceipt(t, f, id, "held")
			usageReviewAge(t, f, "worker")
			info := &core.AgentInfo{Harness: "Codex", Surface: harnessenv.ChatGPTApp}
			if mode == "foreign-host" {
				info.HostID = "different-fixture-host"
			} else {
				info.Harness, info.Surface = "Claude Code", "cli"
			}
			f.senderWakeOp(t, &core.Op{Kind: core.OpRegister, Name: "witness", SessionID: usageReviewPeerThread, Agent: info})
			if _, err := f.e.HookPollFrom(f.ctx, usageReviewPeerThread, "Stop", "", info.HostID, true, false); err != nil {
				t.Fatal(err)
			}
			usageReviewIdle(t, f)
			if got := len(f.ipc.Inputs()); got != 0 {
				t.Fatalf("%s Stop funded a held seat's probe: %d", mode, got)
			}
		})
	}
}

func TestUsageOutcomeCannotSpendRecipientsBackoff(t *testing.T) {
	f, _ := usageReviewRestart(t, "usage_limit_exceeded", "idle", 2)
	id := usageReviewSend(t, f, "worker-two")
	waitUsageReceipt(t, f, id, "held")
	usageReviewIdle(t, f) // first held news also establishes the sender's hold
	usageReviewAge(t, f, "worker-two")
	second := usageReviewSend(t, f, "worker-two")
	waitUsageReceipt(t, f, second, "held")
	usageReviewIdle(t, f)
	if got := len(f.ipc.Inputs()); got != 0 {
		t.Fatalf("held-outcome news spent the recipient's elapsed backoff: %d inputs", got)
	}
}

func TestUsagePeerObservedSuccessReconsidersHeldMail(t *testing.T) {
	f, writers := usageReviewRestart(t, "usage_limit_exceeded", "idle", 2)
	id := usageReviewSend(t, f, f.sender)
	waitUsageReceipt(t, f, id, "held")
	peer := f.senderWakeOp(t, &core.Op{Kind: core.OpSendMessage, Token: f.sender, To: "worker-two", MsgType: core.MsgRequest, Body: "peer setup"})
	deadline := time.Now().Add(3 * time.Second)
	for {
		v, err := f.e.query(f.ctx, func() core.Result {
			return f.e.senderWakeView(f.e.state.Agents["worker-two"], f.e.state.Messages[peer["msg_serial"].(uint64)], time.Now())
		})
		if err != nil {
			t.Fatal(err)
		}
		if v["usage_wake"] == "held" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("setup: peer did not hold")
		}
		<-time.After(10 * time.Millisecond)
	}
	usageReviewAge(t, f, "worker-two")
	f.senderWakeOp(t, &core.Op{Kind: core.OpSendMessage, Token: f.sender, To: "worker-two", MsgType: core.MsgRequest, Body: "peer recovery event"})
	awaitNative(t, f.ipc, 1)
	waitAllWakesDone(t, f.e)
	usageReviewAge(t, f, "worker")
	writers["worker-two"](map[string]any{"type": "task_started", "turn_id": "peer-recovered"})
	writers["worker-two"](map[string]any{"type": "task_complete", "turn_id": "peer-recovered", "last_agent_message": "success"})
	// No mail or hook for worker: only the other seat's real observer fires.
	awaitNative(t, f.ipc, 2)
}
