// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

func TestUsageAnnouncedFYIWaitsForNextActivationWithoutAnotherInput(t *testing.T) {
	f, writers := usageReviewRestart(t, "usage_limit_exceeded", "sequence", 1)
	peer := usageReviewPeerThread
	f.senderWakeOp(t, &core.Op{
		Kind: core.OpRegister, Name: "witness", SessionID: peer,
		Agent: &core.AgentInfo{Harness: "Codex", Surface: harnessenv.ChatGPTApp},
	})
	const body = "quota FYI survives until the recipient activates"
	sent := f.senderWakeOp(t, &core.Op{Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgNotify, Body: body})
	id := sent["msg_serial"].(uint64)
	waitUsageReceipt(t, f, id, "held")
	usageReviewAge(t, f, "worker")
	if _, err := f.e.HookPoll(f.ctx, peer, "Stop", "", true, true); err != nil {
		t.Fatal(err)
	}
	awaitNative(t, f.ipc, 1)
	waitWakeDone(t, f.e, "worker")
	var announced uint64
	_, err := f.e.query(f.ctx, func() core.Result {
		announced = f.e.state.Messages[id].NotifyAnnouncedAt
		return nil
	})
	if err != nil || announced == 0 {
		t.Fatalf("setup: actual input never announced the FYI: %v %v", announced, err)
	}
	write := writers["worker"]
	write(map[string]any{"type": "task_started", "turn_id": "turn-1"})
	write(map[string]any{
		"type": "task_complete", "turn_id": "turn-1", "last_agent_message": nil,
		"error": map[string]any{"codex_error_info": "usage_limit_exceeded", "message": "try again at Jan 1st, 2028 1:00 AM."},
	})
	deadline := time.Now().Add(3 * time.Second)
	for {
		v, err := f.e.query(f.ctx, func() core.Result {
			return core.Result{"ready": f.e.codexTurnReport(f.e.state.Agents["worker"]).Failures == 2}
		})
		if err != nil {
			t.Fatal(err)
		}
		if v["ready"] == true {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("setup: FYI input's quota failure was not observed")
		}
		<-time.After(10 * time.Millisecond)
	}
	read, err := f.e.ReadMail(f.ctx, f.sender, id, false)
	q, _ := read["queue_wake"].(core.Result)
	if err != nil || q["usage_wake"] != "waiting_activation" || q["next_attempt_after"] != nil {
		t.Fatalf("announced FYI falsely promises a retry: %v %v", read, err)
	}
	v, err := f.e.query(f.ctx, func() core.Result {
		m := f.e.state.Messages[id]
		u := f.e.currentUsageWake(f.e.state.Agents["worker"])
		u.after = time.Now().Add(-time.Second) // private boundary, not a production wait
		return core.Result{
			"announced": m.NotifyAnnouncedAt, "consumed": m.Consumed,
			"unread": f.e.state.UnreadMailboxMail(m, "worker"), "queue": f.e.queueWakeView(f.e.state.Agents["worker"], time.Now()),
		}
	})
	if err != nil || v["announced"] != announced || v["consumed"] != false || v["unread"] != false {
		t.Fatalf("FYI announcement or mailbox custody changed: %v %v", v, err)
	}
	if agent, _ := v["queue"].(core.Result); agent["usage_wake"] != "waiting_activation" {
		t.Fatalf("agent diagnostic disagrees with FYI receipt: %v", v)
	}
	if _, err := f.e.HookPoll(f.ctx, peer, "Stop", "", true, true); err != nil {
		t.Fatal(err)
	}
	usageReviewIdle(t, f)
	if got := len(f.ipc.Inputs()); got != 1 {
		t.Fatalf("announced FYI bought another input: %d", got)
	}
	if _, err := f.e.GrantRole(f.ctx, "sender", core.RoleCoordinator); err != nil {
		t.Fatal("setup: grant explicit nudge authority:", err)
	}
	_, err = f.e.Nudge(f.ctx, f.sender, "worker")
	var noMail *core.Error
	if !errors.As(err, &noMail) || noMail.Code != "E_NO_WAKE_MAIL" || len(f.ipc.Inputs()) != 1 {
		t.Fatalf("explicit nudge revived an already announced FYI: %v", err)
	}
	inbox, err := f.e.Inbox(f.ctx, f.worker)
	raw, marshalErr := json.Marshal(inbox)
	if err != nil || marshalErr != nil || !strings.Contains(string(raw), body) {
		t.Fatalf("next recipient activation lost the FYI: %s %v %v", raw, err, marshalErr)
	}
}
