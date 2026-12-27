// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"strings"
	"testing"
	"time"
)

func TestWakePersistedToolEndsCloseWithoutRawOutput(t *testing.T) {
	now := time.Now().UTC()
	call := now.Add(-6 * time.Hour)
	prefix := wakeToolJSON(t, call.Add(-time.Hour), "event_msg", map[string]any{"type": "task_started", "turn_id": "one"})
	for _, tc := range []struct{ request, event, id string }{
		{"function_call", "mcp_tool_call_end", "call"},
		{"function_call", "patch_apply_end", "call"},
		{"custom_tool_call", "patch_apply_end", "call"},
		{"web_search_call", "web_search_end", "item"},
		{"image_generation_call", "image_generation_end", "item"},
	} {
		t.Run(tc.request+"/"+tc.event, func(t *testing.T) {
			request := wakeToolJSON(t, call, "response_item", map[string]any{
				"type": tc.request, "call_id": "call", "id": "item", "status": "in_progress",
			})
			for _, turnID := range []string{"one", "different"} {
				end := wakeToolJSON(t, call.Add(time.Minute), "event_msg", map[string]any{
					"type": tc.event, "call_id": tc.id, "turn_id": turnID, "result": "PRIVATE-RESULT",
				})
				rows := prefix + request + end
				turn, _, _ := scanWakeRollout(t.Context(), strings.NewReader(rows), int64(len(rows)), wakeTurnLookback, now, true)
				if got := !turn.OpenToolCallAt.IsZero(); got != (turnID != "one") {
					t.Fatalf("completion metadata lost correlation: turnID=%s open=%v %+v", turnID, got, turn)
				}
			}
		})
	}
}

func TestWakeTransientToolBeginsDoNotInventUnansweredCalls(t *testing.T) {
	now := time.Now().UTC()
	call := now.Add(-time.Hour)
	for _, kind := range []string{
		"mcp_tool_call_begin", "exec_command_begin", "patch_apply_begin", "web_search_begin",
		"image_generation_begin", "dynamic_tool_call_request", "collab_waiting_begin",
	} {
		rows := wakeToolJSON(t, call.Add(-time.Hour), "event_msg", map[string]any{"type": "task_started", "turn_id": "one"}) +
			wakeToolJSON(t, call, "event_msg", map[string]any{"type": kind, "call_id": "call", "turn_id": "one"})
		turn, _, _ := scanWakeRollout(t.Context(), strings.NewReader(rows), int64(len(rows)), wakeTurnLookback, now, true)
		if !turn.OpenToolCallAt.IsZero() {
			t.Fatalf("transient %s invented durable unanswered-call evidence: %+v", kind, turn)
		}
	}
}
