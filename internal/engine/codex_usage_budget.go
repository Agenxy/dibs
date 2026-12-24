// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// Writer-owned reservation. Only its own unchanged usage episode may refund
// a pre-adapter stop; an old callback must not rewind a newer actual attempt.
type usageAttemptBudget struct {
	owner    *codexUsageWake
	failure  time.Time
	attempts int
	after    time.Time
	charged  time.Time
	keys     []string
}

func (e *Engine) reserveUsageBudget(l *core.Agent, u *codexUsageWake, now time.Time) *usageAttemptBudget {
	b := &usageAttemptBudget{
		owner: u, attempts: u.attempts, after: u.after,
		failure: e.codexTurnReport(l).CompletedAt,
		keys:    e.freshCommandKeys(l.ID, now),
	}
	u.attempts++
	u.after = now.Add(usageProbeDelay(u.attempts))
	b.charged = u.after
	return b
}

func (e *Engine) refundUsageBudget(l *core.Agent, b *usageAttemptBudget) bool {
	if b == nil || e.currentUsageWake(l) != b.owner {
		return false
	}
	u, r := b.owner, e.codexTurnReport(l)
	if u.budget != b || r == nil || !r.CompletedAt.Equal(b.failure) ||
		u.attempts != b.attempts+1 || !u.after.Equal(b.charged) {
		return false
	}
	u.attempts, u.after, u.budget = b.attempts, b.after, nil
	usageBudgetBoundary(u.view, u)
	return true
}

func usageBudgetBoundary(v core.Result, u *codexUsageWake) {
	if v == nil {
		return
	}
	if u.after.IsZero() {
		delete(v, "next_attempt_after")
	} else {
		v["next_attempt_after"] = u.after.UTC()
	}
}
