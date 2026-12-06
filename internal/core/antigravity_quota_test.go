// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"errors"
	"testing"
	"time"
)

func TestAntigravityQuotaRetryRetainsOverrideForSameFailure(t *testing.T) {
	s := antigravityApprovalBoard(t)
	op := Op{
		Kind: OpAntigravityQuotaRetry, AgentID: "sender", To: "worker",
		SessionID: approvalCoreSession, AntigravityStep: 17,
		QuotaFailedAt: t0, QuotaResetAt: t0.Add(48 * time.Hour),
	}
	before := s.Serial
	if err := s.Admit(&op); !errors.Is(err, ErrNotCoordinator) {
		t.Fatalf("member override admission: %v", err)
	}

	s.Agents["sender"].Role = RoleCoordinator
	wrong := op
	wrong.SessionID = "01a10520-0000-7000-8000-000000000098"
	if err := s.Admit(&wrong); err == nil || s.Serial != before || s.Agents[op.To].AntigravityQuotaAttempt != nil {
		t.Fatalf("wrong-binding override reached the fold: %v", err)
	}

	record := func(at time.Time, wantOverride string) {
		t.Helper()
		before := s.Serial
		if err := s.Admit(&op); err != nil {
			t.Fatalf("retry admission: %v", err)
		}
		result, events, err := s.Apply(&op, at)
		if err != nil || len(events) != 1 || s.Serial != before+1 || result["retry_serial"] != s.Serial {
			t.Fatalf("retry must advance the fold once: %v / %v / %v", result, events, err)
		}
		event := events[0]
		if event.Agent != op.To || event.Data["requested_by"] != op.AgentID {
			t.Fatalf("retry event attributed the wrong actor or target: %+v", event)
		}
		worker := s.Agents[op.To]
		got := worker.AntigravityQuotaAttempt
		if got == nil || got.Actor != wantOverride || got.Serial != s.Serial ||
			got.Binding != worker.AntigravityBindingSerial || got.Step != op.AntigravityStep ||
			!got.At.Equal(at) || !got.FailedAt.Equal(op.QuotaFailedAt) || !got.ResetAt.Equal(op.QuotaResetAt) {
			t.Fatalf("retry receipt for %q at %s: %+v", wantOverride, at, got)
		}
	}

	record(t0.Add(time.Minute), "sender")
	op.AgentID = ""
	record(t0.Add(2*time.Hour), "sender")
	op.QuotaFailedAt = t0.Add(2*time.Hour + time.Minute)
	record(t0.Add(4*time.Hour), "")
}
