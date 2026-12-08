// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/testcodexipc"
	"github.com/agenxy/dibs/internal/wakeexec"
)

func TestBoardMarksOldPendingQueueObservationStale(t *testing.T) {
	now := time.Now().UTC()
	issued := now.Add(-time.Hour)
	for _, tc := range []struct {
		name    string
		age     time.Duration
		started time.Time
		state   string
		want    string
	}{
		{"no turn evidence", 26 * time.Minute, time.Time{}, "", "stale"},
		{"fresh queue admission", 0, time.Time{}, "", "pending"},
		{"turn predates wake", 26 * time.Minute, issued.Add(-time.Minute), harnessenv.TurnInProgress, "stale"},
		{"pending after start", 26 * time.Minute, now.Add(-30 * time.Minute), harnessenv.TurnInProgress, "behind_running_turn"},
		{"later turn started", 26 * time.Minute, now.Add(-time.Minute), harnessenv.TurnInProgress, ""},
		{"later turn finished", 26 * time.Minute, now.Add(-20 * time.Minute), harnessenv.TurnBetween, ""},
		{"future turn evidence", 26 * time.Minute, now.Add(time.Minute), harnessenv.TurnInProgress, "stale"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertRetainedQueueView(t, now, issued, tc.age, tc.started, tc.state, tc.want)
		})
	}
}

func TestSendReceiptLabelsPreviousStaleWake(t *testing.T) {
	e, ctx, _, sender := nativeAppEngine(t)
	now := time.Now().UTC()
	issued := now.Add(-time.Hour)
	boardView, err := e.query(ctx, func() core.Result {
		agent := e.state.Agents["worker"]
		plan := wakePlan{
			thread: threadIDOf(agent), session: wakeSessionOf(agent),
			createdSerial: agent.CreatedSerial, queueEpoch: e.wakers.queueEpoch.Load(),
			commandEpoch: e.commandEpoch[agent.ID],
		}
		e.noteQueueObservation(plan, agent.ID, wakeexec.QueueObservation{
			Delivery: wakeexec.QueueOnly, Admission: "retained", Pending: "pending",
			At: now.Add(-30 * time.Minute), IssuedAt: issued, AgeSource: "notice",
		})
		return e.queueWakeView(agent, now)
	})
	if err != nil || boardView["pending"] != "stale" || boardView["wake_age_seconds"] != int64(3600) {
		t.Fatalf("setup did not observe a stale earlier wake on the board: %v / %v", boardView, err)
	}
	receipt, err := e.Do(ctx, &core.Op{
		Kind: core.OpSendMessage, Token: sender, To: "worker", MsgType: core.MsgRequest, Body: "new request",
	})
	if _, ok := receipt["msg_serial"].(uint64); err != nil || !ok {
		t.Fatalf("setup send did not store mail: %v / %v", receipt, err)
	}
	view, _ := receipt["queue_wake"].(core.Result)
	if view["scope"] != "previous" || view["issued_at"] != issued {
		t.Fatalf("receipt lost the historical observation: %v", view)
	}
	if view["pending"] == "stale" || view["wake_age_seconds"] != nil {
		t.Errorf("send receipt displays stale state or age for an earlier wake: %v", view)
	}
	if note, _ := receipt["note"].(string); !strings.Contains(note, "earlier wake, before this message") {
		t.Errorf("send note does not explicitly label the previous wake: %q", note)
	}
}

func assertRetainedQueueView(
	t *testing.T, now, issued time.Time, age time.Duration, started time.Time, state, want string,
) {
	t.Helper()
	e, ctx, _, _ := nativeAppEngine(t)
	observed := now.Add(-age)
	if _, err := e.query(ctx, func() core.Result {
		agent := e.state.Agents["worker"]
		plan := wakePlan{
			thread: threadIDOf(agent), session: wakeSessionOf(agent),
			createdSerial: agent.CreatedSerial, queueEpoch: e.wakers.queueEpoch.Load(),
			commandEpoch: e.commandEpoch[agent.ID],
		}
		e.noteQueueObservation(plan, agent.ID, wakeexec.QueueObservation{
			Admission: "retained", Pending: "pending", At: observed, IssuedAt: issued, AgeSource: "notice",
		})
		if !started.IsZero() {
			e.wakers.mu.Lock()
			e.wakers.noteAppBoardTurnLocked(agent.ID, plan.nativeContactFence(), harnessenv.TurnActivity{
				State: state, ObservedAt: now,
			}, started)
			e.wakers.mu.Unlock()
		}
		return nil
	}); err != nil {
		t.Fatal("setup queue observation:", err)
	}
	view := workerBoardQueue(t, e, ctx)
	if view["admission"] != "retained" || view["observed_at"] != observed || view["issued_at"] != issued {
		t.Fatalf("board lost the queue observation or changed its timestamps: %v", view)
	}
	if want == "" {
		if view["scope"] != "previous" || view["pending"] != nil || view["turn_started_at"] != started {
			t.Fatalf("later turn did not retire the stale observation: %v", view)
		}
	} else if view["pending"] != want {
		t.Errorf("board pending = %v for observation aged %v, want %q", view["pending"], age, want)
	}
}

func TestBoardRetiresQueueObservationAfterFinishingHook(t *testing.T) {
	e, ctx, _, _ := nativeAppEngine(t)
	now := time.Now().UTC()
	issued, observed := now.Add(-time.Hour), now.Add(-30*time.Minute)
	if _, err := e.query(ctx, func() core.Result {
		agent := e.state.Agents["worker"]
		plan := wakePlan{
			thread: threadIDOf(agent), session: wakeSessionOf(agent),
			createdSerial: agent.CreatedSerial, queueEpoch: e.wakers.queueEpoch.Load(),
			commandEpoch: e.commandEpoch[agent.ID],
		}
		e.noteQueueObservation(plan, agent.ID, wakeexec.QueueObservation{
			Admission: "retained", Pending: "pending", At: observed, IssuedAt: issued,
		})
		return nil
	}); err != nil {
		t.Fatal("setup queue observation:", err)
	}
	if got := workerBoardQueue(t, e, ctx)["pending"]; got != "stale" {
		t.Fatalf("setup board pending = %v, want stale", got)
	}
	if r, err := e.HookPoll(ctx, testcodexipc.Thread, "Stop", "", true, true); err != nil || r["error"] != nil {
		t.Fatalf("setup finishing hook: %v / %v", r, err)
	}
	view := workerBoardQueue(t, e, ctx)
	finished, _ := view["finishing_hook_at"].(time.Time)
	if view["scope"] != "previous" || view["pending"] != nil || !finished.After(now) || view["issued_at"] != issued {
		t.Fatalf("finishing hook did not retire the stale observation: %v", view)
	}
}

func workerBoardQueue(t *testing.T, e *Engine, ctx context.Context) core.Result {
	t.Helper()
	board, err := e.Board(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range board["agents"].([]map[string]any) {
		if row["id"] == "worker" {
			view, _ := row["queue_wake"].(core.Result)
			return view
		}
	}
	t.Fatal("board omitted the worker")
	return nil
}
