// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

// A seat registered from a cloud-environment Codex run can never be woken from
// this computer, and its provenance says so before any queue command runs. The
// board and the sender's receipt must both say that and give the recovery,
// rather than calling it dormant and the delivery in progress. Found live: a
// Run 3 seat sat "dormant" for three days while every wake failed with "no
// rollout found" and every sender was told delivery was under way.
func TestCloudBoundSeatIsUnreachableOnBoardAndSend(t *testing.T) {
	t.Setenv("DIBS_DIR", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("DIBS_TEST_FORBID_APP_OPEN", "1")
	e, ctx, worker, sender := nativeAppEngine(t)
	e.SetHumanNotifier(noContactDesktop{})
	if res, err := e.Do(ctx, &core.Op{
		Kind: core.OpUpdate, Token: worker, Agent: &core.AgentInfo{Surface: harnessenv.ChatGPTCloudExec},
	}); err != nil || res["ok"] != true {
		t.Fatalf("setup: cloud surface update failed: %v %v", res, err)
	}
	if _, err := e.Do(ctx, &core.Op{Kind: core.OpSweep, StaleAgents: []string{"worker"}}); err != nil {
		t.Fatal("setup dormancy:", err)
	}
	setup, err := e.query(ctx, func() core.Result {
		l := e.state.Agents["worker"]
		return core.Result{"dormant": l.Sleeping(), "surface": surfaceOf(l), "thread": threadIDOf(l)}
	})
	if err != nil || setup["dormant"] != true || setup["surface"] != harnessenv.ChatGPTCloudExec || setup["thread"] == "" {
		t.Fatalf("setup did not produce a dormant cloud-bound seat with a thread: %v %v", setup, err)
	}

	board, err := e.Board(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var row map[string]any
	for _, candidate := range board["agents"].([]map[string]any) {
		if candidate["id"] == "worker" {
			row = candidate
		}
	}
	wake, _ := row["wake"].(string)
	if row["status"] != core.StatusUnreachable || !strings.Contains(wake, cloudBindingReason) ||
		!strings.Contains(wake, bindingRemedy) || strings.Contains(wake, "thread is gone") {
		t.Errorf("cloud-bound seat is not reported unreachable with its recovery: %+v", row)
	}

	sent, err := e.Do(ctx, &core.Op{Kind: core.OpSendMessage, Token: sender, To: "worker", MsgType: core.MsgRequest, Body: "private request"})
	if err != nil {
		t.Fatal("send:", err)
	}
	waitWakeDone(t, e, "worker")
	note, _ := sent["note"].(string)
	if !strings.Contains(note, cloudBindingReason) || !strings.Contains(note, bindingRemedy) ||
		strings.Contains(note, "in progress") {
		t.Errorf("sender was not told the cloud binding cannot be woken: %q", note)
	}
}
