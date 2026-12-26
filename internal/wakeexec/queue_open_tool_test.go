// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package wakeexec

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/testexec"
)

func TestQueueContactUsesOpenCallBeyondUpdatedAtGrace(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "codex")
	if out, err := exec.Command("go", "build", "-o", binary, "./testdata/codexqueue").CombinedOutput(); err != nil {
		t.Fatalf("setup: fixture build: %v: %s", err, out)
	}
	testexec.PrepareExecutable(t, exec.Command(binary, "--version"))
	const thread = "b6bcfd2d-65df-40a2-93a2-88259357e7ac"
	for _, scenario := range []string{"running", "restarted", "quit", "unknown", "closed"} {
		t.Run(scenario, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("CODEX_HOME", home)
			t.Setenv("DIBS_DIR", t.TempDir())
			var issued time.Time
			argv := []string{binary, "queue", "--thread", thread, "--message", Compose("question")}
			out := RunCommandsObserved(argv, nil, "worker", "", time.Second, time.Second, func(o QueueObservation) {
				if !o.IssuedAt.IsZero() {
					issued = o.IssuedAt
				}
			})
			if !out.OK || issued.IsZero() {
				t.Fatalf("setup: actual queue admission failed: %+v issued=%s", out, issued)
			}
			now := time.Now().UTC()
			called := now.Add(-6 * time.Hour)
			app := harnessenv.WakeAppLifetime{Known: true, StartedAt: called.Add(-time.Hour), ObservedAt: now}
			switch scenario {
			case "restarted":
				app.StartedAt = called.Add(time.Hour)
			case "quit":
				app.StartedAt = time.Time{}
			case "unknown":
				app = harnessenv.WakeAppLifetime{}
			}
			prior := queueAppLifetime.Load()
			queueAppLifetime.Store(func() harnessenv.WakeAppLifetime {
				// A real process sample is dated AFTER the rollout was read.
				// Comparing it to a pre-probe clock would always reject it.
				copyApp := app
				if copyApp.Known {
					copyApp.ObservedAt = time.Now()
				}
				return copyApp
			})
			t.Cleanup(func() { queueAppLifetime.Store(prior) })
			var rows strings.Builder
			enc := json.NewEncoder(&rows)
			data := []map[string]any{
				{"type": "session_meta", "payload": map[string]any{"id": thread}},
				{"type": "event_msg", "timestamp": called.Add(-time.Hour), "payload": map[string]any{"type": "task_started", "turn_id": "one"}},
				{"type": "response_item", "timestamp": called, "payload": map[string]any{"type": "custom_tool_call", "call_id": "call", "input": "PRIVATE-INPUT"}},
			}
			if scenario == "closed" {
				data = append(data, map[string]any{
					"type": "response_item", "timestamp": called,
					"payload": map[string]any{"type": "custom_tool_call_output", "call_id": "call", "output": "PRIVATE-OUTPUT"},
				})
			}
			for _, row := range data {
				if err := enc.Encode(row); err != nil {
					t.Fatal(err)
				}
			}
			dir := filepath.Join(home, "sessions")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "rollout-open-"+thread+".jsonl")
			if err := os.WriteFile(path, []byte(rows.String()), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, called, called); err != nil {
				t.Fatal(err)
			}
			got, turn := ObserveQueueContactTurn(t.Context(), binary, thread, issued, now.Add(-2*time.Minute))
			want := QueueContactReady
			if scenario == "running" {
				want = QueueContactActive
				if turn.OpenToolCallAt.IsZero() {
					t.Fatal("active verdict dropped its open-call metadata")
				}
			}
			if got != want {
				t.Fatalf("real queue/thread RPC verdict=%v want=%v turn=%+v", got, want, turn)
			}
		})
	}
}
