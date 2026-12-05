// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/wakeexec"
)

func TestBoardMarksOldPendingQueueObservationStale(t *testing.T) {
	now := time.Now().UTC()
	issued := now.Add(-time.Hour)
	for _, tc := range []struct {
		name    string
		age     time.Duration
		started time.Time
		want    string
	}{
		{"no turn evidence", 26 * time.Minute, time.Time{}, "stale"},
		{"fresh queue admission", 0, time.Time{}, "pending"},
		{"turn predates wake", 26 * time.Minute, issued.Add(-time.Minute), "stale"},
		{"running turn followed wake", 26 * time.Minute, now.Add(-time.Minute), "behind_running_turn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertRetainedQueueView(t, now, issued, tc.age, tc.started, tc.want)
		})
	}
}

func assertRetainedQueueView(
	t *testing.T, now, issued time.Time, age time.Duration, started time.Time, want string,
) {
	t.Helper()
	e, ctx, _, _ := nativeAppEngine(t)
	observed := now.Add(-age)
	if _, err := e.query(ctx, func() core.Result {
		agent := e.state.Agents["worker"]
		plan := wakePlan{
			thread: threadIDOf(agent), session: wakeSessionOf(agent),
			createdSerial: agent.CreatedSerial, queueEpoch: e.wakers.queueEpoch,
			commandEpoch: e.commandEpoch[agent.ID],
		}
		e.noteQueueObservation(plan, agent.ID, wakeexec.QueueObservation{
			Admission: "retained", Pending: "pending", At: observed, IssuedAt: issued, AgeSource: "notice",
		})
		if !started.IsZero() {
			e.wakers.mu.Lock()
			e.wakers.noteAppBoardTurnLocked(agent.ID, plan.nativeContactFence(), harnessenv.TurnActivity{
				State: harnessenv.TurnInProgress, ObservedAt: now,
			}, started)
			e.wakers.mu.Unlock()
		}
		return nil
	}); err != nil {
		t.Fatal("setup queue observation:", err)
	}
	board, err := e.Board(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var view core.Result
	for _, row := range board["agents"].([]map[string]any) {
		if row["id"] == "worker" {
			view, _ = row["queue_wake"].(core.Result)
		}
	}
	if view["admission"] != "retained" || view["observed_at"] != observed || view["issued_at"] != issued {
		t.Fatalf("board lost the queue observation or changed its timestamps: %v", view)
	}
	if view["pending"] != want {
		t.Errorf("board pending = %v for observation aged %v, want %q", view["pending"], age, want)
	}
}
