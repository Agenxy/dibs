// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestNudgeUnsubmittedCallCanRepeatWithoutSpendingBackoff(t *testing.T) {
	f, _ := usageReviewRestart(t, "usage_limit_exceeded", "idle", 1, false)
	id := transitionPendingMail(t, f)
	waitUsageReceipt(t, f, id, "held")
	before := usageBudgetSnapshot(t, f)
	first, err := f.e.Nudge(f.ctx, f.sender, "worker")
	if err != nil || first["status"] != "check_pending" {
		t.Fatalf("setup: first nudge did not start its own check: %v %v", first, err)
	}
	blocked := waitNudgeResult(t, f)
	if blocked["status"] != "not_attempted" || blocked["accepted"] != false || len(f.ipc.Inputs()) != 0 {
		t.Fatalf("setup: missing operator route did not refuse input: %v", blocked)
	}
	assertUsageBudgetUnchanged(t, f, id, before)
	// The route is still missing, so this discriminates unspent-receipt reuse
	// without changing the route/binding fence and accidentally hiding the bug.
	second, err := f.e.Nudge(f.ctx, f.sender, "worker")
	if err != nil || second["nudge_id"] == first["nudge_id"] || second["status"] != "check_pending" {
		t.Fatalf("not_attempted consumed this failure's only nudge: %v %v", second, err)
	}
	waitNudgeResult(t, f)
	assertUsageBudgetUnchanged(t, f, id, before)
	f.e.SetWakeCommands(map[string]WakeCommand{"codex": {Argv: []string{
		filepath.Join(t.TempDir(), "codex"), "queue", "--thread", "{thread}", "--message", "{message}",
	}}})
	third, err := f.e.Nudge(f.ctx, f.sender, "worker")
	if err != nil || third["nudge_id"] == second["nudge_id"] {
		t.Fatalf("clearing the real gate did not permit a new receipt: %v %v", third, err)
	}
	settled := waitNudgeResult(t, f)
	repeat, err := f.e.Nudge(f.ctx, f.sender, "worker")
	if err != nil || settled["status"] != "attempted" || settled["accepted"] != true ||
		repeat["nudge_id"] != third["nudge_id"] || len(f.ipc.Inputs()) != 1 {
		t.Fatalf("submitted input did not reserve exactly one attempt: %v %v %v inputs=%d", settled, repeat, err, len(f.ipc.Inputs()))
	}
}

func TestUsageUnsubmittedOrdinaryEventKeepsBackoff(t *testing.T) {
	f, _ := usageReviewRestart(t, "usage_limit_exceeded", "idle", 1, false)
	id := transitionPendingMail(t, f)
	waitUsageReceipt(t, f, id, "held")
	usageReviewAge(t, f, "worker") // only the private clock boundary, not the delivery gate
	before := usageBudgetSnapshot(t, f)
	next := transitionPendingMail(t, f)
	waitUsageReceipt(t, f, next, "not_attempted")
	assertUsageBudgetUnchanged(t, f, next, before)
}

// The public-path cases above cover admission. Drive the shared runner with
// an admitted plan here, then let real recipient completion erase its input before
// that runner's receipt/freshness preflight. No adapter should be entered.
func TestUsageLaterPreflightRefundsItsOwnBudget(t *testing.T) {
	f := newUsageCheckFixture(t)
	id := transitionPendingMail(t, f)
	waitUsageReceipt(t, f, id, "held")
	before := usageBudgetSnapshot(t, f)
	var plan wakePlan
	v, err := f.e.query(f.ctx, func() core.Result {
		l := f.e.state.Agents["worker"]
		u := f.e.currentUsageWake(l)
		u.probe = true
		u.budget = f.e.reserveUsageBudget(l, u, time.Now())
		u.view = f.e.usageCheckPending(l)
		u.view["usage_wake"] = "attempt_pending"
		event, _ := f.e.usagePendingEvent(l)
		var ok bool
		plan, ok = f.e.wakeFor(l, core.MsgRequest, event)
		plan = f.e.checkedUsagePlan(l, plan, true)
		return core.Result{"planned": ok, "budget": plan.usageBudget != nil}
	})
	if err != nil || v["planned"] != true || v["budget"] != true {
		t.Fatalf("setup: real planner did not retain the reservation: %v %v", v, err)
	}
	defer f.e.wakeExited("worker", plan.thread, false)
	var mail []uint64
	if _, err := f.e.query(f.ctx, func() core.Result {
		for _, m := range f.e.state.Inbox("worker") {
			mail = append(mail, m.Serial)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, serial := range mail {
		if _, err := f.e.ReadMail(f.ctx, f.worker, serial, false); err != nil {
			t.Fatal("setup: recipient full message read:", err)
		}
		if _, err := f.e.Do(f.ctx, &core.Op{
			Kind: core.OpRespond, Token: f.worker, MsgSerial: serial, Disposition: "done", Body: "fixture completed before input",
		}); err != nil {
			t.Fatal("setup: recipient completion:", err)
		}
	}
	v, err = f.e.query(f.ctx, func() core.Result {
		keys := f.e.freshCommandKeys("worker", time.Now())
		return core.Result{"keys": len(keys), "live": keys}
	})
	if err != nil || v["keys"] != 0 {
		t.Fatalf("setup: preflight still has actual input to submit: %v %v", v, err)
	}
	f.e.runWakeAndReport(plan, "worker")
	after := usageBudgetSnapshot(t, f)
	if after["attempts"] != before["attempts"] || after["after"] != before["after"] || len(f.ipc.Inputs()) != 1 {
		t.Fatalf("pre-adapter stop spent quota budget: before=%v after=%v inputs=%d", before, after, len(f.ipc.Inputs()))
	}
}

func TestUsageBudgetOldRefundCannotRewindNewerReservation(t *testing.T) {
	f := newUsageCheckFixture(t)
	id := transitionPendingMail(t, f)
	waitUsageReceipt(t, f, id, "held")
	var oldPlan wakePlan
	v, err := f.e.query(f.ctx, func() core.Result {
		l := f.e.state.Agents["worker"]
		u := f.e.currentUsageWake(l)
		older := f.e.reserveUsageBudget(l, u, time.Now())
		u.budget = older
		oldPlan = wakePlan{
			agent: l.ID, usageProbe: true, usageBudget: older,
			createdSerial: u.fence.created, session: u.fence.session, thread: u.fence.thread,
			queueEpoch: u.fence.queueEpoch, commandEpoch: u.fence.commandEpoch,
		}
		newer := f.e.reserveUsageBudget(l, u, time.Now().Add(time.Millisecond))
		u.budget = newer
		u.view = core.Result{"usage_wake": "attempt_pending", "outcome": "newer reservation pending"}
		count, after := u.attempts, u.after
		refunded := f.e.refundUsageBudget(l, older)
		return core.Result{"old_refunded": refunded, "count_same": u.attempts == count, "after_same": u.after.Equal(after)}
	})
	if err != nil || v["old_refunded"] != false || v["count_same"] != true || v["after_same"] != true {
		t.Fatalf("an old refund rewound the newer reservation: %v %v", v, err)
	}
	f.e.finishUsageWakeAttempt(oldPlan, false)
	v, err = f.e.query(f.ctx, func() core.Result {
		return copyUsageView(f.e.currentUsageWake(f.e.state.Agents["worker"]).view)
	})
	if err != nil || v["usage_wake"] != "attempt_pending" || v["outcome"] != "newer reservation pending" {
		t.Fatalf("old preflight callback rewrote the newer receipt: %v %v", v, err)
	}
}

func TestUsageBudgetOldRefundCannotRewindNewerFailure(t *testing.T) {
	f := newUsageCheckFixture(t)
	id := transitionPendingMail(t, f)
	waitUsageReceipt(t, f, id, "held")
	var budget *usageAttemptBudget
	v, err := f.e.query(f.ctx, func() core.Result {
		l := f.e.state.Agents["worker"]
		u := f.e.currentUsageWake(l)
		budget = f.e.reserveUsageBudget(l, u, time.Now())
		u.budget = budget
		return core.Result{"failure": f.e.codexTurnReport(l).CompletedAt}
	})
	if err != nil {
		t.Fatal(err)
	}
	observeTransitionCause(t, f, "new-limit", "usage_limit_exceeded", v["failure"].(time.Time))
	before := usageBudgetSnapshot(t, f)
	v, err = f.e.query(f.ctx, func() core.Result {
		return core.Result{"refunded": f.e.refundUsageBudget(f.e.state.Agents["worker"], budget)}
	})
	after := usageBudgetSnapshot(t, f)
	if err != nil || v["refunded"] != false || after["attempts"] != before["attempts"] || after["after"] != before["after"] {
		t.Fatalf("old refund rewound a newer observed quota failure: %v %v %v %v", before, after, v, err)
	}
}

func usageBudgetSnapshot(t *testing.T, f usageCheckFixture) core.Result {
	t.Helper()
	v, err := f.e.query(f.ctx, func() core.Result {
		u := f.e.currentUsageWake(f.e.state.Agents["worker"])
		if u == nil {
			return nil
		}
		return core.Result{"attempts": u.attempts, "after": u.after}
	})
	if err != nil || v == nil {
		t.Fatalf("setup: no usage budget: %v %v", v, err)
	}
	return v
}

func assertUsageBudgetUnchanged(t *testing.T, f usageCheckFixture, id uint64, before core.Result) {
	t.Helper()
	after := usageBudgetSnapshot(t, f)
	read, err := f.e.ReadMail(f.ctx, f.sender, id, false)
	v, _ := read["queue_wake"].(core.Result)
	boundary, _ := v["next_attempt_after"].(time.Time)
	if err != nil || after["attempts"] != before["attempts"] || after["after"] != before["after"] ||
		!boundary.Equal(before["after"].(time.Time)) {
		t.Errorf("unsubmitted attempt spent backoff: before=%v after=%v public=%v err=%v", before, after, v, err)
	}
}
