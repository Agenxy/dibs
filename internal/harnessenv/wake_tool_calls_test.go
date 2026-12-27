// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestWakeOpenToolsSnapshotAndAppendAgree(t *testing.T) {
	for _, kind := range []string{"function_call", "custom_tool_call", "local_shell_call", "tool_search_call", "web_search_call", "image_generation_call"} {
		t.Run(kind, func(t *testing.T) {
			now := time.Now().UTC()
			start, call := now.Add(-23*time.Hour), now.Add(-6*time.Hour)
			prefix := wakeToolJSON(t, start, "event_msg", map[string]any{"type": "task_started", "turn_id": "one"})
			request := wakeToolJSON(t, call, "response_item", map[string]any{
				"type": kind, "call_id": "call-a", "id": "item-a", "status": "in_progress", "arguments": "PRIVATE-ARGUMENTS",
			})
			output := "function_call_output"
			switch kind {
			case "custom_tool_call":
				output = "custom_tool_call_output"
			case "tool_search_call":
				output = "tool_search_output"
			case "web_search_call", "image_generation_call":
				output = kind
			}
			result := wakeToolJSON(t, call.Add(time.Hour), "response_item", map[string]any{
				"type": output, "call_id": "call-a", "id": "item-a", "status": "completed", "output": "PRIVATE-OUTPUT",
			})
			for _, rows := range []string{prefix + request, prefix + request + result} {
				snapshot, _, _ := scanWakeRollout(t.Context(), strings.NewReader(rows), int64(len(rows)), wakeTurnLookback, now, true)
				cursor := wakeRolloutCursor{}
				// Every possible chunk boundary, including inside correlation
				// IDs and JSON escapes, goes through the production append fold.
				for _, b := range []byte(rows) {
					cursor.foldAppend([]byte{b}, now, nil)
				}
				want := call
				if strings.HasSuffix(rows, result) {
					want = time.Time{}
				}
				if !snapshot.OpenToolCallAt.Equal(want) || !cursor.turn.OpenToolCallAt.Equal(want) {
					t.Fatalf("snapshot/append lost call state: snapshot=%+v append=%+v want=%s", snapshot, cursor.turn, want)
				}
				encoded, err := json.Marshal(snapshot)
				if err != nil || strings.Contains(string(encoded), "PRIVATE-") || strings.Contains(string(encoded), "call-a") {
					t.Fatalf("tool content or correlation ID escaped the cursor: %s / %v", encoded, err)
				}
			}
		})
	}
}

func TestWakeOpenToolsConcurrentAndUncertainRows(t *testing.T) {
	now := time.Now().UTC()
	start, call := now.Add(-23*time.Hour), now.Add(-6*time.Hour)
	row := func(kind, id string) string {
		return wakeToolJSON(t, call, "response_item", map[string]any{"type": kind, "call_id": id})
	}
	prefix := wakeToolJSON(t, start, "event_msg", map[string]any{"type": "task_started", "turn_id": "one"})
	a, b := row("function_call", "a"), row("custom_tool_call", "b")
	context := func(kind, id string) string {
		data, err := json.Marshal(map[string]any{
			"type": "response_item", "timestamp": call,
			"payload":  map[string]any{"type": kind, "call_id": id, "name": "browser_tabs", "namespace": "agent"},
			"metadata": map[string]any{"additional_context_tool_output": true},
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(data) + "\n"
	}
	cases := []struct {
		name, rows string
		open       bool
	}{
		{"two-open", a + b, true},
		{"other-output", a + b + row("custom_tool_call_output", "b"), true},
		{"both-closed", a + b + row("custom_tool_call_output", "b") + row("function_call_output", "a"), false},
		{"duplicate-then-closed", a + a + row("function_call_output", "a"), false},
		{"same-id-different-family", a + row("custom_tool_call", "a") + row("custom_tool_call_output", "a"), true},
		{"app-context-before-call", context("function_call_output", "") + a, true},
		{"app-context-during-call", a + context("function_call_output", ""), true},
		{"app-context-then-closed", a + context("function_call_output", "") + row("function_call_output", "a"), false},
		{"app-context-answers-call", a + context("function_call_output", "a"), false},
		{"app-context-call-without-id", a + context("function_call", ""), false},
		{"missing-id", a + row("function_call_output", ""), false},
		{"malformed-output", a + "{\"type\":\"response_item\",\"payload\":\n", false},
		{"partial-output", a + strings.TrimSuffix(row("function_call_output", "a"), "\n"), false},
		{"future-output", a + wakeToolJSON(t, now.Add(time.Hour), "response_item", map[string]any{"type": "function_call_output", "call_id": "a"}), false},
		{"unrecognized-server-status", a + wakeToolJSON(t, call, "response_item", map[string]any{"type": "web_search_call", "id": "b", "status": "new-status"}), false},
		{"abort", a + wakeToolJSON(t, call, "event_msg", map[string]any{"type": "turn_aborted", "turn_id": "one"}), false},
		{"failure", a + wakeToolJSON(t, call, "event_msg", map[string]any{"type": "task_complete", "turn_id": "one", "error": map[string]any{"codex_error_info": "other"}}), false},
		{"new-turn", a + wakeToolJSON(t, call, "event_msg", map[string]any{"type": "task_started", "turn_id": "two"}), false},
		{"oversized", a + wakeToolJSON(t, call, "response_item", map[string]any{"type": "function_call_output", "call_id": "a", "output": strings.Repeat("x", maxWakeTurnRecord+1)}), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data := prefix + tc.rows
			turn, _, _ := scanWakeRollout(t.Context(), strings.NewReader(data), int64(len(data)), wakeTurnLookback, now, true)
			if got := !turn.OpenToolCallAt.IsZero(); got != tc.open {
				t.Fatalf("unanswered-call evidence=%v want=%v: %+v", got, tc.open, turn)
			}
		})
	}
}

func TestWakeOpenToolBoundCountsConcurrentCallsNotTurnHistory(t *testing.T) {
	now := time.Now().UTC()
	call := now.Add(-time.Hour)
	start := wakeToolJSON(t, call.Add(-time.Hour), "event_msg", map[string]any{"type": "task_started", "turn_id": "one"})
	for _, closeCalls := range []bool{true, false} {
		var rows strings.Builder
		rows.WriteString(start)
		for i := range 2 * maxWakeToolCalls {
			payload := map[string]any{"type": "function_call", "call_id": fmt.Sprint(i)}
			rows.WriteString(wakeToolJSON(t, call, "response_item", payload))
			if closeCalls {
				payload["type"] = "function_call_output"
				rows.WriteString(wakeToolJSON(t, call, "response_item", payload))
			}
		}
		rows.WriteString(wakeToolJSON(t, call, "response_item", map[string]any{"type": "function_call", "call_id": "last"}))
		turn, _, _ := scanWakeRollout(t.Context(), strings.NewReader(rows.String()), int64(rows.Len()), wakeTurnLookback, now, true)
		if !turn.OpenToolCallAt.IsZero() != closeCalls {
			t.Fatalf("history/concurrency bound confused: closed=%v turn=%+v", closeCalls, turn)
		}
	}
}

func wakeToolJSON(t *testing.T, at time.Time, kind string, payload map[string]any) string {
	t.Helper()
	row, err := json.Marshal(map[string]any{"type": kind, "timestamp": at, "payload": payload})
	if err != nil {
		t.Fatal(err)
	}
	return string(row) + "\n"
}
