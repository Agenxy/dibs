// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"
)

const maxWakeToolCalls = 512

// Only opaque correlation IDs and dates live in the cursor, never names,
// arguments, input or output. Overflow loses the additional activity proof.
type wakeToolCalls struct {
	open    map[string]time.Time
	unknown bool
}

func (c *wakeToolCalls) read(line []byte, now time.Time, currentTurn string) {
	if c.unknown || (!bytes.Contains(line, []byte(`"response_item"`)) && !bytes.Contains(line, []byte(`"event_msg"`))) {
		return
	}
	var row struct {
		Type      string    `json:"type"`
		Timestamp time.Time `json:"timestamp"`
		Payload   struct {
			Type   string `json:"type"`
			CallID string `json:"call_id"`
			ID     string `json:"id"`
			Status string `json:"status"`
			TurnID string `json:"turn_id"`
		} `json:"payload"`
		Metadata struct {
			// The app adds context such as open browser tabs or an automation
			// run as an output that answers no call.
			Context bool `json:"additional_context_tool_output"`
		} `json:"metadata"`
	}
	if json.Unmarshal(line, &row) != nil {
		*c = wakeToolCalls{unknown: true}
		return
	}
	if row.Type == "event_msg" {
		c.readEvent(row.Payload.Type, row.Payload.CallID, row.Payload.TurnID, currentTurn, row.Timestamp, now)
		return
	}
	if row.Type != "response_item" {
		return
	}
	if row.Timestamp.IsZero() || row.Timestamp.After(now) {
		*c = wakeToolCalls{unknown: true}
		return
	}
	kind, id, closes := wakeToolKey(row.Payload.Type, row.Payload.CallID, row.Payload.ID, row.Payload.Status)
	if closes && id == "" && row.Metadata.Context {
		return
	}
	c.readItem(kind, id, closes, row.Timestamp)
}

func (c *wakeToolCalls) readItem(kind, id string, closes bool, at time.Time) {
	if kind == "" {
		return
	}
	if kind == "unknown" || id == "" || len(id) > 256 {
		*c = wakeToolCalls{unknown: true}
		return
	}
	c.apply(kind+":"+id, at, closes)
}

func (c *wakeToolCalls) readEvent(kind, id, turn, current string, at, now time.Time) {
	switch kind {
	case "task_started", "turn_started", "task_complete", "turn_completed", "turn_aborted":
		// Valid boundaries are handled before reaching this method.
		*c = wakeToolCalls{unknown: true}
		return
	}
	if turn != "" && turn != current {
		return
	}
	family := ""
	switch kind {
	case "mcp_tool_call_end", "patch_apply_end":
		family = "function"
	case "web_search_end":
		family = "web_search_call"
	case "image_generation_end":
		family = "image_generation_call"
	default:
		// Current Codex persists these completion events, but not tool
		// begin notifications. A transient begin cannot invent an open call.
		return
	}
	if id == "" || len(id) > 256 || at.IsZero() || at.After(now) {
		*c = wakeToolCalls{unknown: true}
		return
	}
	c.apply(family+":"+id, at, true)
	if kind == "patch_apply_end" {
		c.apply("custom:"+id, at, true) // apply_patch has both function and freeform wire forms
	}
}

func (c *wakeToolCalls) apply(key string, at time.Time, closes bool) {
	if c.open == nil {
		c.open = map[string]time.Time{}
	}
	if closes {
		delete(c.open, key)
	} else {
		if prior, exists := c.open[key]; !exists || at.Before(prior) {
			c.open[key] = at
		}
	}
	if len(c.open) > maxWakeToolCalls {
		*c = wakeToolCalls{unknown: true}
	}
}

func wakeToolKey(kind, call, id, status string) (string, string, bool) {
	switch kind {
	case "function_call", "local_shell_call":
		return "function", call, false
	case "function_call_output":
		return "function", call, true
	case "custom_tool_call":
		return "custom", call, false
	case "custom_tool_call_output":
		return "custom", call, true
	case "tool_search_call":
		return "search", call, false
	case "tool_search_output":
		return "search", call, true
	case "web_search_call", "image_generation_call":
		// Server tools finish in their own item, not a separate output.
		// An absent/unrecognized status cannot establish an open call.
		switch status {
		case "in_progress", "searching", "generating":
			return kind, id, false
		case "completed", "failed", "incomplete", "cancelled":
			return kind, id, true
		}
		return "unknown", "", false
	}
	if strings.HasSuffix(kind, "_call") || strings.HasSuffix(kind, "_call_output") {
		return "unknown", "", false
	}
	return "", "", false
}

func (c *wakeToolCalls) project(turn *WakeTurn) {
	turn.OpenToolCallAt = time.Time{}
	if c.unknown || turn.State != TurnInProgress || turn.StartedAt.IsZero() {
		return
	}
	for _, started := range c.open {
		if started.Before(turn.StartedAt) {
			continue
		}
		if turn.OpenToolCallAt.IsZero() || started.After(turn.OpenToolCallAt) {
			turn.OpenToolCallAt = started
		}
	}
}
