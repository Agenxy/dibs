// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/codexipc"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

func TestNudgeRefreshesOwnEvidenceBeforeDelivery(t *testing.T) {
	for _, mode := range []string{"success", "running", "ordinary-error", "refusal", "missing"} {
		t.Run(mode, func(t *testing.T) {
			f := newUsageCheckFixture(t)
			id := transitionPendingMail(t, f)
			waitUsageReceipt(t, f, id, "held")
			freshNudgeRollout(t, f.path, mode)
			first, err := f.e.Nudge(f.ctx, f.sender, "worker")
			if err != nil || first["status"] != "check_pending" {
				t.Fatalf("setup: held-seat nudge refused before own refresh: %v %v", first, err)
			}
			v := waitNudgeResult(t, f)
			if mode == "refusal" {
				if v["status"] != "not_attempted" || !strings.Contains(strings.ToLower(v["outcome"].(string)), "refus") ||
					len(f.ipc.Inputs()) != 1 {
					t.Fatalf("fresh refusal must explain why no input was offered: %v inputs=%d", v, len(f.ipc.Inputs()))
				}
				return
			}
			if v["status"] != "attempted" || v["accepted"] != true || len(f.ipc.Inputs()) != 2 {
				t.Fatalf("fresh own evidence did not settle one actual delivery: %v inputs=%d", v, len(f.ipc.Inputs()))
			}
			if mode != "missing" && v["ordinary_path"] != true {
				t.Fatalf("newer own evidence was not labelled ordinary delivery: %v", v)
			}
		})
	}
}

// A restarted harness may publish a new rollout root before an old append
// watcher follows it. This isolates that real race: the public nudge must read
// the current own file, rather than waiting for the old watch to update core.
func freshNudgeRollout(t *testing.T, previous, mode string) {
	t.Helper()
	root, err := os.MkdirTemp("", "nf-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	// Keep the actual private socket available at the new root. Changing only
	// CODEX_HOME would instead test a missing app, not refreshed own evidence.
	if err := os.Rename(filepath.Join(os.Getenv("CODEX_HOME"), "ipc"), filepath.Join(root, "ipc")); err != nil {
		t.Fatal("setup: relocate private fixture endpoint:", err)
	}
	if mode != "missing" {
		prior, err := os.ReadFile(previous)
		if err != nil {
			t.Fatal(err)
		}
		var data bytes.Buffer
		data.Write(prior)
		enc := json.NewEncoder(&data)
		payloads := []map[string]any{{"type": "task_started", "turn_id": "fresh-nudge-turn"}}
		if mode != "running" {
			end := map[string]any{"type": "task_complete", "turn_id": "fresh-nudge-turn", "last_agent_message": "fixture success"}
			if mode == "refusal" || mode == "ordinary-error" {
				code := "internal_server_error"
				if mode == "refusal" {
					code = "cyber_policy"
				}
				end["last_agent_message"] = nil
				end["error"] = map[string]any{"codex_error_info": code, "message": "fixture failure"}
			}
			payloads = append(payloads, end)
		}
		for _, p := range payloads {
			if err := enc.Encode(map[string]any{"type": "event_msg", "timestamp": time.Now().UTC(), "payload": p}); err != nil {
				t.Fatal(err)
			}
		}
		dir := filepath.Join(root, "sessions")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "rollout-fresh-"+testcodexipc.Thread+".jsonl"), data.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CODEX_HOME", root)
	if owned, err := codexipc.Owned(t.Context(), testcodexipc.Thread); err != nil || !owned {
		t.Fatalf("setup: refreshed rollout root lost the private app route: owned=%v err=%v", owned, err)
	}
}

func waitNudgeResult(t *testing.T, f usageCheckFixture) core.Result {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		v, err := f.e.query(f.ctx, func() core.Result {
			n := f.e.currentUsageNudge(f.e.state.Agents["worker"])
			if n != nil && n.settled {
				return copyUsageView(n.view)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if v != nil {
			waitAllWakesDone(t, f.e)
			return v
		}
		if time.Now().After(deadline) {
			t.Fatal("nudge outcome did not settle")
		}
		<-time.After(10 * time.Millisecond)
	}
}
