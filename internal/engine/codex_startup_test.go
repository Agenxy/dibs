// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

func TestCodexStartupObservesExistingRefusalsWithoutMail(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	now := time.Now().UTC()
	completed := writeStartupRefusals(t, home, testcodexipc.Thread, now.Add(-time.Minute))
	st := core.NewState("startup-fixture", core.DefaultLimits())
	for _, op := range []*core.Op{
		{
			Kind: core.OpRegister, Name: "worker", NewToken: "worker-token", SessionID: testcodexipc.Thread,
			Agent: &core.AgentInfo{Harness: "Codex", Surface: harnessenv.ChatGPTApp},
		},
		{Kind: core.OpRegister, Name: "lead", NewToken: "lead-token"},
		{Kind: core.OpGrantRole, To: "lead", Mode: core.RoleCoordinator},
	} {
		if _, _, err := st.Apply(op, now); err != nil {
			t.Fatalf("setup %s: %v", op.Kind, err)
		}
	}
	ledger := &memLedger{}
	e := New(st, ledger, deadProber{})
	go e.Run(ctx)
	defer func() { cancel(); <-e.Done() }()
	for {
		board, err := e.Board(ctx)
		if err != nil {
			t.Fatalf("startup did not report the existing stuck seat: %v", err)
		}
		for _, row := range board["agents"].([]map[string]any) {
			if row["id"] == "worker" && row["turn"] == "stuck" {
				assertCodexStartupRefusals(t, e, ledger, completed)
				return
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("startup did not report the existing stuck seat")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func writeStartupRefusals(t *testing.T, home, thread string, at time.Time) time.Time {
	t.Helper()
	dir := filepath.Join(home, "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var rows strings.Builder
	fmt.Fprintf(&rows, `{"type":"session_meta","payload":{"id":%q}}`+"\n", thread)
	for i := 1; i <= core.CodexTurnFailureThreshold; i++ {
		fmt.Fprintf(&rows, `{"type":"event_msg","timestamp":%q,"payload":{"type":"task_started","turn_id":"turn-%d"}}`+"\n",
			at.Format(time.RFC3339Nano), i)
		at = at.Add(time.Second)
		fmt.Fprintf(&rows, `{"type":"event_msg","timestamp":%q,"payload":{"type":"task_complete","turn_id":"turn-%d",`+
			`"last_agent_message":null,"error":{"codex_error_info":"cyber_policy"}}}`+"\n", at.Format(time.RFC3339Nano), i)
	}
	if err := os.WriteFile(filepath.Join(dir, "rollout-existing-"+thread+".jsonl"), []byte(rows.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return at
}

func assertCodexStartupRefusals(t *testing.T, e *Engine, ledger *memLedger, completed time.Time) {
	t.Helper()
	diagnosis, err := e.DiagnoseWake(t.Context(), "lead-token", "worker")
	if err != nil || diagnosis["turn"] != "stuck" {
		t.Fatalf("diagnosis missed the stuck seat: %v / %v", diagnosis, err)
	}
	res, err := e.query(t.Context(), func() core.Result {
		var report *core.CodexTurnReport
		observations, coordinators := 0, 0
		for _, op := range ledger.ops {
			if op.Kind == core.OpCodexTurnObserved && op.AgentID == "worker" {
				observations++
				report = op.CodexTurnReport
			}
		}
		for _, ev := range e.ring {
			if ev.Type == "wake.turn_stuck" && ev.Agent == "worker" && ev.To == "lead" {
				coordinators++
			}
		}
		return core.Result{
			"report": report, "observations": observations, "coordinator_contacts": coordinators,
			"human_contacts": len(e.state.Contacts), "sender_watches": len(e.senderWakeWatches),
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	report, _ := res["report"].(*core.CodexTurnReport)
	if !report.Stuck() || report.Outcome != core.CodexTurnModelRefusal || !report.CompletedAt.Equal(completed) ||
		res["observations"] != 1 || res["coordinator_contacts"] != 1 ||
		res["human_contacts"] != 0 || res["sender_watches"] != 0 {
		t.Fatalf("incorrect startup evidence or delivery side effects: %v / %+v", res, report)
	}
}
