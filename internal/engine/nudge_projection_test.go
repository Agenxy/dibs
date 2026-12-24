// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

func TestNudgeOutcomeProjectionsKeepAgentAndMessageEvidenceDistinct(t *testing.T) {
	f := newUsageCheckFixture(t)
	id := transitionPendingMail(t, f)
	waitUsageReceipt(t, f, id, "held")
	if _, err := f.e.GrantRole(f.ctx, "sender", core.RoleCoordinator); err != nil {
		t.Fatal("setup: grant diagnostics authority:", err)
	}
	first, err := f.e.Nudge(f.ctx, f.sender, "worker")
	if err != nil || first["nudge_id"] == nil {
		t.Fatalf("setup: nudge: %v %v", first, err)
	}
	settled := waitNudgeResult(t, f)
	read, err := f.e.ReadMail(f.ctx, f.sender, id, false)
	if err != nil {
		t.Fatal(err)
	}
	diag, err := f.e.DiagnoseWake(f.ctx, f.sender, "worker")
	if err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]any{"read_mail": read["nudge"], "diagnose_wake": diag["last_nudge"]} {
		v, _ := raw.(core.Result)
		if v["nudge_id"] != settled["nudge_id"] || v["status"] != settled["status"] ||
			v["accepted"] != settled["accepted"] || v["scope"] != "agent" {
			t.Errorf("%s lost the settled agent-scoped nudge receipt: %v, want %v", name, v, settled)
		}
	}
}
