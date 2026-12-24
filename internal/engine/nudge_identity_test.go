// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"errors"
	"testing"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

func TestNudgeReceiptDoesNotSurviveChangedSeatIdentity(t *testing.T) {
	for _, mode := range []string{"thread", "host", "surface"} {
		t.Run(mode, func(t *testing.T) {
			f := newUsageCheckFixture(t)
			id := transitionPendingMail(t, f)
			waitUsageReceipt(t, f, id, "held")
			first, err := f.e.Nudge(f.ctx, f.sender, "worker")
			if err != nil || first["nudge_id"] == nil {
				t.Fatalf("setup: initial nudge: %v %v", first, err)
			}
			waitNudgeResult(t, f)
			op := &core.Op{Kind: core.OpUpdate, Token: f.worker}
			code := "E_BAD_NUDGE"
			switch mode {
			case "thread":
				op.SessionAlias, op.V7Semantics = usageReviewPeerThread, true
				code = "E_NO_USAGE_HOLD"
			case "host":
				op.Agent = &core.AgentInfo{HostID: "another-fixture-host"}
			case "surface":
				op.Agent = &core.AgentInfo{Surface: harnessenv.ChatGPTCloudExec}
			}
			if _, err := f.e.Do(f.ctx, op); err != nil {
				t.Fatal("setup: change seat identity:", err)
			}
			waitAllWakesDone(t, f.e)
			before := len(f.ipc.Inputs())
			_, err = f.e.Nudge(f.ctx, f.sender, "worker")
			var refused *core.Error
			if !errors.As(err, &refused) || refused.Code != code || len(f.ipc.Inputs()) != before {
				t.Fatalf("%s change reused old manual authority or receipt: %v inputs=%d->%d", mode, err, before, len(f.ipc.Inputs()))
			}
		})
	}
}
