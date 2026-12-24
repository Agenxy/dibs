// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"fmt"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

func TestUsageAcceptedFailureReholdsOneUnreadMessageWithoutStop(t *testing.T) {
	f, writers := usageReviewRestart(t, "usage_limit_exceeded", "sequence", 1)
	peer := usageReviewPeerThread
	f.senderWakeOp(t, &core.Op{
		Kind: core.OpRegister, Name: "witness", SessionID: peer,
		Agent: &core.AgentInfo{Harness: "Codex", Surface: harnessenv.ChatGPTApp},
	})
	// This is the ONLY message in the test. All later triggers are real
	// lifecycle receipts or rollout observations, never another send.
	sent := f.senderWakeOp(t, &core.Op{Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgRequest, Body: "one unread request"})
	id := sent["msg_serial"].(uint64)
	waitUsageReceipt(t, f, id, "held")
	first := usageReviewNotices(t, f, "sender")[id]
	if first.IsZero() {
		t.Fatal("setup: first held episode has no sender notice")
	}
	usageReviewAge(t, f, "worker")
	if _, err := f.e.HookPoll(f.ctx, peer, "Stop", "", true, true); err != nil {
		t.Fatal(err)
	}
	awaitNative(t, f.ipc, 1)
	waitWakeDone(t, f.e, "worker")
	setup, err := f.e.query(f.ctx, func() core.Result {
		w := f.e.senderWakeWatches["worker"]
		if w == nil || w.items[id] == nil {
			return nil
		}
		return core.Result{"turn": w.items[id].turnID, "offered": f.e.commandWritten["mail:"+noticeKey("worker", id)]}
	})
	if err != nil || setup["turn"] != "turn-1" || setup["offered"] != true {
		t.Fatalf("setup: the one message has no actual accepted-turn attribution: %v %v", setup, err)
	}
	write := writers["worker"]
	write(map[string]any{"type": "task_started", "turn_id": "turn-1"})
	write(map[string]any{
		"type": "task_complete", "turn_id": "turn-1", "last_agent_message": nil,
		"error": map[string]any{"codex_error_info": "usage_limit_exceeded", "message": "try again at Jan 1st, 2028 1:00 AM."},
	})
	// No Stop for worker: its watcher must recognize the exact offered turn.
	deadline := time.Now().Add(3 * time.Second)
	for {
		v, err := f.e.query(f.ctx, func() core.Result {
			r := f.e.codexTurnReport(f.e.state.Agents["worker"])
			return core.Result{"observed": r != nil && r.Failures == 2 && f.e.codexTurnCauses["worker"].cause == harnessenv.CodexCauseUsageLimit}
		})
		if err != nil {
			t.Fatal(err)
		}
		if v["observed"] == true {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("setup: actual accepted turn's limit failure was not attributed")
		}
		<-time.After(10 * time.Millisecond)
	}
	v, err := f.e.query(f.ctx, func() core.Result {
		u := f.e.currentUsageWake(f.e.state.Agents["worker"])
		m := f.e.state.Messages[id]
		return core.Result{
			"status": u.view["usage_wake"], "after": u.after,
			"offered":  f.e.commandWritten["mail:"+noticeKey("worker", id)],
			"messages": len(f.e.state.Messages), "unread": f.e.state.UnreadMailboxMail(m, "worker"),
		}
	})
	if err != nil || v["status"] != "held" || v["offered"] != false || v["messages"] != 1 || v["unread"] != true {
		t.Fatalf("accepted limit failure stranded the one unread message: %v %v", v, err)
	}
	if after, ok := v["after"].(time.Time); !ok || time.Until(after) <= time.Minute {
		t.Fatalf("new failure did not preserve grown backoff: %v", v)
	}
	if after := usageReviewNotices(t, f, "sender")[id]; !after.IsZero() && !after.Equal(first) {
		t.Fatalf("same failure episode woke the sender twice: %v -> %v", first, after)
	}
	usageReviewAge(t, f, "worker")
	if _, err := f.e.HookPoll(f.ctx, peer, "Stop", "", true, true); err != nil {
		t.Fatal(err)
	}
	awaitNative(t, f.ipc, 2)
	waitWakeDone(t, f.e, "worker")
	write(map[string]any{"type": "task_started", "turn_id": "turn-2"})
	write(map[string]any{"type": "task_complete", "turn_id": "turn-2", "last_agent_message": "success"})
	deadline = time.Now().Add(3 * time.Second)
	for {
		v, err := f.e.query(f.ctx, func() core.Result {
			l := f.e.state.Agents["worker"]
			r := f.e.codexTurnReport(l)
			u := f.e.currentUsageWake(l)
			return core.Result{"closed": r != nil && r.Failures == 0 && f.e.codexTurnCauses[l.ID].cause == "" &&
				(u == nil || (u.episode.IsZero() && u.after.IsZero())), "messages": len(f.e.state.Messages)}
		})
		if err != nil || v["messages"] != 1 {
			t.Fatalf("one-message success control changed the mail: %v %v", v, err)
		}
		if v["closed"] == true {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("successful retry did not end its usage-limit episode")
		}
		<-time.After(10 * time.Millisecond)
	}
}

func TestOrdinaryTerminalCheckAddsNoUselessSenderUpdate(t *testing.T) {
	f, _ := usageReviewRestart(t, "internal_server_error", "no-owner", 1)
	usageReviewSend(t, f, f.sender)
	usageReviewIdle(t, f)
	inbox, err := f.e.Inbox(f.ctx, f.sender)
	if err != nil {
		t.Fatal(err)
	}
	if text := fmt.Sprint(inbox["agent_updates"]); text != "[]" && text != "<nil>" {
		t.Fatalf("ordinary terminal check added useless sender news: %v", inbox["agent_updates"])
	}
}
