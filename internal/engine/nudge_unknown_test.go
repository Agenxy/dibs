// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

func TestNudgeUnknownNativeSubmissionNeverRetriesOrFallsBack(t *testing.T) {
	checkNudgeFailedRoute(t, "disconnect", "native_app", 1)
}

func TestNudgeFailedQueueAttemptNeverArmsTimerRetry(t *testing.T) {
	checkNudgeFailedRoute(t, "no-owner", "app_queue", 0)
}

func checkNudgeFailedRoute(t *testing.T, mode, route string, inputs int) {
	t.Helper()
	f, _ := usageReviewRestart(t, "usage_limit_exceeded", mode, 1)
	id := transitionPendingMail(t, f)
	waitUsageReceipt(t, f, id, "held")
	first, err := f.e.Nudge(f.ctx, f.sender, "worker")
	if err != nil || first["nudge_id"] == nil {
		t.Fatalf("setup: explicit held-seat nudge: %v %v", first, err)
	}
	settled := waitNudgeResult(t, f)
	repeat, err := f.e.Nudge(f.ctx, f.sender, "worker")
	if err != nil || repeat["nudge_id"] != first["nudge_id"] ||
		settled["accepted"] != false || settled["status"] != "attempted" || settled["route"] != route ||
		len(f.ipc.Inputs()) != inputs {
		t.Fatalf("failed input retried, changed route or claimed acceptance: %v %v inputs=%d", settled, err, len(f.ipc.Inputs()))
	}
	v, err := f.e.query(f.ctx, func() core.Result {
		f.e.wakers.mu.Lock()
		defer f.e.wakers.mu.Unlock()
		return core.Result{"retry": f.e.wakers.deferred["worker"] != nil}
	})
	if err != nil || v["retry"] != false {
		t.Fatalf("unknown manual input armed a timer retry: %v %v", v, err)
	}
}
