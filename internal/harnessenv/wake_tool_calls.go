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

func (c *wakeToolCalls) read(line []byte, now time.Time) {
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
		} `json:"payload"`
	}
	if json.Unmarshal(line, &row) != nil {
		*c = wakeToolCalls{unknown: true}
		return
	}
	if row.Type == "event_msg" {
		switch row.Payload.Type {
		case "task_started", "turn_started", "task_complete", "turn_completed", "turn_aborted":
			// Valid boundaries are handled before reaching this method. A
			// malformed or future boundary cannot preserve open-call proof.
			*c = wakeToolCalls{unknown: true}
		}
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
	if kind == "unknown" {
		*c = wakeToolCalls{unknown: true}
		return
	}
	if kind == "" {
		return
	}
	if id == "" || len(id) > 256 {
		*c = wakeToolCalls{unknown: true}
		return
	}
	c.apply(kind+":"+id, row.Timestamp, closes)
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
