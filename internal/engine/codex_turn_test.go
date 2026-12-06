// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

func TestCodexTerminalRolloutReportsFailureAndOneContactPerEpisode(t *testing.T) {
	f := newAcceptedContactFixture(t)
	coordinator := f.senderWakeOp(t, &core.Op{Kind: core.OpRegister, Name: "lead"})["token"].(string)
	if _, err := f.e.GrantRole(f.ctx, "lead", core.RoleCoordinator); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(os.Getenv("CODEX_HOME"), "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(dir, "rollout-terminal-"+testcodexipc.Thread+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	enc := json.NewEncoder(file)
	write := func(kind string, at time.Time, payload map[string]any) {
		t.Helper()
		if err := enc.Encode(map[string]any{"type": kind, "timestamp": at, "payload": payload}); err != nil {
			t.Fatal(err)
		}
	}
	prior := time.Now().UTC().Add(-time.Minute)
	write("session_meta", prior, map[string]any{"id": testcodexipc.Thread})
	write("event_msg", prior, map[string]any{"type": "task_started", "turn_id": "earlier-turn"})
	id, accepted := f.send(t, core.MsgRequest, 1)
	waitSenderWakeUpdate(t, f, "queued behind a running turn")
	complete := func(id string, code string) time.Time {
		t.Helper()
		start := time.Now().UTC()
		write("event_msg", start, map[string]any{"type": "task_started", "turn_id": id})
		end := time.Now().UTC()
		payload := map[string]any{"type": "task_complete", "turn_id": id, "duration_ms": 72416, "last_agent_message": "fixture reply"}
		if code != "" {
			payload["last_agent_message"] = nil
			payload["error"] = map[string]any{"codex_error_info": code}
		}
		write("event_msg", end, payload)
		return end
	}
	waitStatus := func(at time.Time, failures, contacts int) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			res, err := f.e.query(f.ctx, func() core.Result {
				r := f.e.state.Agents["worker"].CodexTurnReport
				if r == nil || !r.CompletedAt.Equal(at) {
					return nil
				}
				count := 0
				for _, ev := range f.e.ring {
					if ev.Type == "wake.turn_stuck" && ev.To == "lead" && ev.Agent == "worker" {
						count++
					}
				}
				return core.Result{"failures": r.Failures, "coordinator_contacts": count, "human_contacts": len(f.e.state.Contacts)}
			})
			if err != nil {
				t.Fatal(err)
			}
			if res != nil {
				if res["failures"] != failures || res["coordinator_contacts"] != contacts || res["human_contacts"] != 0 {
					t.Fatalf("unexpected state after terminal observation: %v", res)
				}
				return
			}
			<-time.After(15 * time.Millisecond)
		}
		t.Fatalf("rollout completion %s was not observed", at)
	}
	first := complete("new-turn", "cyber_policy")
	if !first.After(accepted) {
		t.Fatal("setup: failed task should follow the accepted wake")
	}
	waitSenderWakeUpdate(t, f, fmt.Sprintf("Message #%d: turn failed (model refusal)", id))
	waitStatus(first, 1, 0)
	read, err := f.e.ReadMail(f.ctx, f.sender, id, true)
	if err != nil {
		t.Fatal(err)
	}
	if view, _ := read["queue_wake"].(core.Result); view["outcome"] != "turn_failed:model_refusal" {
		t.Fatalf("read_mail lost the exact receipt's failure: %v", read)
	}
	waitStatus(complete("second", "other"), 2, 0)
	waitStatus(complete("third", "cyber_policy"), 3, 1)
	// The stuck notice has no message number. inbox shows it and consumes
	// nothing, so the hint must name the call that clears it, or every Stop
	// repeats it to an agent that did exactly what the hint said.
	leadWaiting := func() string {
		t.Helper()
		var line string
		if _, err := f.e.query(f.ctx, func() core.Result { line = f.e.waiting("lead", time.Now()); return nil }); err != nil {
			t.Fatal(err)
		}
		return line
	}
	if line := leadWaiting(); !strings.Contains(line, "clear at your next check_in") {
		t.Fatalf("stuck notice hint does not say how it clears: %q", line)
	}
	if _, err := f.e.Inbox(f.ctx, coordinator); err != nil {
		t.Fatal(err)
	}
	if line := leadWaiting(); !strings.Contains(line, "consecutive Codex turn failures") && !strings.Contains(line, "check_in") {
		t.Fatalf("setup: inbox was expected to leave the notice outstanding: %q", line)
	}
	if _, err := f.e.Do(f.ctx, &core.Op{Kind: core.OpAckBoard, Token: coordinator}); err != nil {
		t.Fatal(err)
	}
	if line := leadWaiting(); strings.Contains(line, "check_in") {
		t.Fatalf("check_in did not clear the stuck notice the hint pointed it at: %q", line)
	}
	waitStatus(complete("fourth", "other"), 3, 1)
	diagnosis, err := f.e.DiagnoseWake(f.ctx, coordinator, "worker")
	if err != nil || diagnosis["turn"] != "stuck" {
		t.Fatalf("coordinator diagnosis lost the stuck state: %v / %v", diagnosis, err)
	}
	board, err := f.e.Board(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range board["agents"].([]map[string]any) {
		if row["id"] == "worker" && row["turn"] != "stuck" {
			t.Fatalf("board lost the stuck state: %v", row)
		}
	}
	if got := f.sweep(t, accepted.Add(acceptedContactTestBound+time.Second), id); got["contacts"] != 0 || got["pending"] != true {
		t.Fatalf("known failure woke the person or marked mail read: %v", got)
	}
	if len(f.ipc.Inputs()) != 1 {
		t.Fatalf("observation retried the refused turn: %v inputs", len(f.ipc.Inputs()))
	}
	waitStatus(complete("recovery", ""), 0, 1)
	waitStatus(complete("new-failure-1", "other"), 1, 1)
	waitStatus(complete("new-failure-2", "other"), 2, 1)
	waitStatus(complete("new-failure-3", "other"), 3, 2)
	var batch bytes.Buffer
	enc = json.NewEncoder(&batch)
	complete("second-recovery", "")
	complete("batched-failure-1", "other")
	complete("batched-failure-2", "other")
	last := complete("batched-failure-3", "other")
	if _, err := file.Write(batch.Bytes()); err != nil {
		t.Fatal(err)
	}
	waitStatus(last, 3, 3)
	newMail := f.senderWakeOp(t, &core.Op{
		Kind: core.OpSendMessage, Token: f.sender, To: "worker",
		MsgType: core.MsgRequest, Body: "new request after an observed failure",
	})
	if notification, _ := newMail["queue_wake"].(core.Result); notification["outcome"] != "turn_failed:error" || notification["scope"] != "previous" {
		t.Fatalf("send misattributed a previous turn to new mail: %v", newMail)
	}
}
