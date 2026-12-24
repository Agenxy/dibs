// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"errors"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestNudgePriorCallerDoesNotGainNewFailureAuthority(t *testing.T) {
	f := newUsageCheckFixture(t)
	mail := f.senderWakeOp(t, &core.Op{
		Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgRequest, Body: "first sender",
	})["msg_serial"].(uint64)
	waitUsageReceipt(t, f, mail, "held")
	first, err := f.e.Nudge(f.ctx, f.sender, "worker")
	if err != nil || first["nudge_id"] == nil {
		t.Fatalf("setup: first sender nudge: %v %v", first, err)
	}
	awaitNative(t, f.ipc, 2)
	waitAllWakesDone(t, f.e)
	var failure time.Time
	_, err = f.e.query(f.ctx, func() core.Result {
		failure = f.e.currentUsageNudge(f.e.state.Agents["worker"]).failure
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The old sender's mail is really read, not removed with a test setter.
	if _, err := f.e.Inbox(f.ctx, f.worker); err != nil {
		t.Fatal("setup: recipient mailbox read:", err)
	}
	other := f.senderWakeOp(t, &core.Op{Kind: core.OpRegister, Name: "second-sender"})["token"].(string)
	f.write(map[string]any{"type": "task_started", "turn_id": "next-failure"})
	f.write(map[string]any{
		"type": "task_complete", "turn_id": "next-failure", "last_agent_message": nil,
		"error": map[string]any{"codex_error_info": "usage_limit_exceeded", "message": "try again at Jan 1st, 2028 1:00 AM."},
	})
	deadline := time.Now().Add(3 * time.Second)
	for {
		res, queryErr := f.e.query(f.ctx, func() core.Result {
			r := f.e.codexTurnReport(f.e.state.Agents["worker"])
			return core.Result{"fresh": r != nil && r.CompletedAt.After(failure)}
		})
		if queryErr != nil {
			t.Fatal(queryErr)
		}
		if res["fresh"] == true {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("setup: next failure was not observed")
		}
		<-time.After(10 * time.Millisecond)
	}
	// Send only after the completed failure is visible: a check between the
	// started/completed writes would correctly select ordinary live delivery.
	id := f.senderWakeOp(t, &core.Op{
		Kind: core.OpSendMessage, Token: other, To: "worker", MsgType: core.MsgRequest, Body: "other sender",
	})["msg_serial"].(uint64)
	waitUsageReceipt(t, f, id, "held")
	_, err = f.e.Nudge(f.ctx, f.sender, "worker")
	var refused *core.Error
	if !errors.As(err, &refused) || refused.Code != "E_NUDGE_FORBIDDEN" || len(f.ipc.Inputs()) != 2 {
		t.Fatalf("prior receipt granted power over another sender's new mail: %v", err)
	}
}

func TestNudgePlanCannotRegainTimerRetryAfterOutcomeReplacement(t *testing.T) {
	// Queue execution replaces CommandOutcome. The explicit plan identity,
	// not a flag inside that replaced result, must still prevent a timer retry.
	plan := wakePlan{nudge: &usageNudge{}}
	if plan.retryAllowed() {
		t.Fatal("a nudge with a fresh command outcome regained timer retry permission")
	}
}

func TestNudgeOutcomeCannotFundCappedCallersRecovery(t *testing.T) {
	f, _ := usageReviewRestart(t, "usage_limit_exceeded", "idle", 2)
	id := usageReviewSend(t, f, "worker-two")
	waitUsageReceipt(t, f, id, "held")
	usageReviewIdle(t, f)
	usageReviewAge(t, f, "worker-two")
	first, err := f.e.Nudge(f.ctx, "worker-two", "worker")
	if err != nil || first["nudge_id"] == nil {
		t.Fatalf("setup: capped sender nudge: %v %v", first, err)
	}
	waitNudgeResult(t, f)
	usageReviewIdle(t, f)
	if n := len(f.ipc.Inputs()); n != 1 {
		t.Fatalf("the outcome spent the capped caller's own backoff: %d inputs, want target's one", n)
	}
}
