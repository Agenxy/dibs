// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package procinfo

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

// The caller's deadline timer may be runnable without having published
// cancellation yet. Model that ordering without competing real-time timers.
type pendingSnapshotParentDeadline struct {
	context.Context
	at time.Time
}

func (p pendingSnapshotParentDeadline) Deadline() (time.Time, bool) { return p.at, true }

func TestSnapshotBudgetInheritsEqualParentDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		parent := pendingSnapshotParentDeadline{Context: ctx, at: time.Now().Add(time.Millisecond)}
		wait, stop := SnapshotBudgetContext(WithSnapshotBudget(parent))
		defer stop()
		if deadline, ok := wait.Deadline(); !ok || deadline != parent.at {
			t.Fatalf("snapshot did not retain the caller's deadline: %v", deadline)
		}
		synctest.Sleep(2 * time.Millisecond)
		if err := wait.Err(); err != nil {
			t.Fatalf("snapshot stopped before the caller's timer completed: %v", err)
		}
		cancel()
		if err := wait.Err(); err != context.Canceled {
			t.Fatalf("snapshot did not follow caller cancellation: %v", err)
		}
	})
}
