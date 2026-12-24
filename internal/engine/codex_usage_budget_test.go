// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestUsageBudgetMissingReportKeepsChargeWithoutRefund(t *testing.T) {
	e := &Engine{state: core.NewState("budget-test", core.DefaultLimits())}
	l := &core.Agent{}
	now := time.Date(2026, time.December, 24, 12, 0, 0, 0, time.UTC)
	u := &codexUsageWake{attempts: 2, after: now.Add(-time.Minute)}
	if e.codexTurnReport(l) != nil {
		t.Fatal("setup: expected no terminal report")
	}
	b := e.reserveUsageBudget(l, u, now)
	if b != nil || u.attempts != 3 || !u.after.Equal(now.Add(usageProbeDelay(3))) {
		t.Fatalf("missing report must keep the charge without a refundable reservation: budget=%v attempts=%d after=%v", b, u.attempts, u.after)
	}
	if e.refundUsageBudget(l, b) || u.attempts != 3 || !u.after.Equal(now.Add(usageProbeDelay(3))) {
		t.Fatal("missing-report reservation refunded its charge")
	}
}
