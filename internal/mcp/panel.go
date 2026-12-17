// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"encoding/json"

	"github.com/agenxy/dibs/internal/core"
)

// panelPayload trims board/mailbox state down to exactly the fields the panel
// template reads.
//
// This is not premature tidying. The payload travels in tool-result _meta, the
// MCP App's private backchannel, so it does not enter model context. It is still
// sent on every panel-bearing call, however, and unbounded invisible transport
// is still waste: send only what the template draws.
func panelPayload(raw core.Result) core.Result {
	// Normalise to plain JSON types FIRST.
	//
	// core.Result is a named map type and the engine returns typed slices
	// ([]core.Event, []core.Message). Neither satisfies `case map[string]any` or
	// `.([]any)` in a type switch. Go treats a named type as distinct. That has
	// silently produced a wrong answer three times in this file's history: a
	// summary reporting 0 agents over 7, a board dropped entirely, and a mailbox
	// panel suppressed while holding mail. One round-trip removes the whole class.
	in := core.Result{}
	if b, err := json.Marshal(raw); err == nil {
		var m map[string]any
		if json.Unmarshal(b, &m) == nil {
			for k, v := range m {
				in[k] = v
			}
		}
	}
	out := core.Result{}
	for _, k := range []string{"view", "agent_id", "act_token"} {
		if v, ok := in[k]; ok {
			out[k] = v
		}
	}
	// core.Result is a named map type, so a board stored as a plain
	// map[string]any does NOT satisfy a core.Result assertion. Both shapes occur
	// depending on whether the value came straight from the engine or through a
	// JSON round-trip: accept either, or the board silently vanishes.
	if b := asMap(in["board"]); b != nil {
		out["board"] = trimBoard(b)
	}
	if box, present := in["inbox"]; present {
		msgs := extractMessages(box)
		if msgs == nil {
			// Absence means no mailbox update; an explicit empty read must
			// clear the old cards after a successful human action.
			msgs = []map[string]any{}
		}
		out["inbox"] = msgs
	}
	// await_events returns BECAUSE something changed; the panel shows what.
	// Cap the activity list. A cursor reaching back far enough returns the whole
	// history (261 events in one observed call) which is neither readable nor
	// worth the payload. The newest are the ones the human is looking for.
	all := asMaps(in["events"])
	if n := len(all); n > maxPanelEvents {
		all = all[n-maxPanelEvents:]
	}
	var evs []map[string]any
	for _, e := range all {
		evs = append(evs, pick(e, eventFields))
	}
	if evs != nil {
		out["events"] = evs
	}
	return out
}

// agentFields / slotFields / msgFields are what board_app.html actually renders.
// Adding a field here without using it in the template is how payloads rot.
var (
	agentFields = []string{
		"id", "name", "kind", "status", "description", "last_coordination_at", "agent",
		"host", "local_host_label", "name_aliases", // derived display and search evidence
		// WHY an agent stopped counting as live. Without it the panel shows
		// "out of touch" beside a last-contact time of "now", which reads as a
		// broken panel rather than a dead agent, and it cannot tell a crashed
		// process from an agent that never gave a pid and is simply quiet.
		"stale_reason",
		// The name a human chose, when the id could not carry it. Without it a
		// fleet named in a non-Latin script reads `agent`, `agent-2`, `agent-3`.
		"display_name",
		"queued", "possible_forks",
	}
	slotFields = []string{"id", "text", "refs", "dirs"}
)

// channelFields / memberFields are what the Dibs tab renders. Same discipline
// as agentFields: a field added here and not drawn is payload rot.
var (
	channelFields = []string{
		"id", "topic", "owner", "queue",
		"unacked_announcements", "abandoned_announcements", "blocked_announcements",
		"departed_unacked",
	}
	memberFields = []string{"agent", "auto", "score", "threshold", "scorer", "evidence"}
)

// `state` is load-bearing, not decoration. `response` is a plain STRING: the
// disposition an agent chose (approved / denied / declined / acked) lives only
// in state, so without it the panel can show that a request was answered but
// never whether it was granted. That is the one thing the reader needs.
var (
	// `attachments` is here because the panel dropped it: a message carrying a
	// blob rendered identically to one carrying nothing, so "review the attached
	// evidence" showed no attachment at all. The shared renderer displays them.
	// grant, adopt and merge are here because approving a request PERFORMS them, and a
	// card that shows only the body shows only what the sender chose to say
	// about it. Redaction blanks body and response by name; these fields are the
	// typed effect and are exactly what the reader needs.
	// milestones, progress and deliverable are a request as a task: drawn by
	// the shared renderer's taskHTML.
	msgFields = []string{
		"serial", "type", "from", "to", "body", "response", "state", "attachments", "grant", "adopt",
		"milestones", "progress", "deliverable", "merge",
		"response_window_s",
		"request_priority", "queue_priority", "queue_rank", "queue_by", "queue_order_locked", "queue_lock_by",
	}
	eventFields = []string{"serial", "type", "agent", "to", "ts"}
)

// maxPanelEvents bounds the activity list: enough to see what just happened,
// not so many that the panel becomes a log file.
const maxPanelEvents = 40

func trimBoard(b map[string]any) core.Result {
	out := core.Result{}
	for _, k := range []string{"node", "serial", "bridge_build_drift"} {
		if v, ok := b[k]; ok {
			out[k] = v
		}
	}
	var agents []map[string]any
	for _, raw := range asMaps(b["agents"]) {
		agents = append(agents, trimPanelAgent(raw))
	}
	out["agents"] = agents
	// Contact alerts are daemon-authored metadata only. The panel needs them
	// to show the same outstanding human-contact state as the web board.
	if alerts, ok := b["contact_alerts"]; ok {
		out["contact_alerts"] = alerts
	}
	if cold, ok := b["claude_cold_contact"]; ok {
		out["claude_cold_contact"] = cold
	}

	// Spaces, trimmed the same way and for the same reason: this payload is
	// sent to every host on every board call, so anything the template does not
	// draw is context the model pays for and nobody reads. Membership carries
	// its score and evidence because SPEC-CHANNELS.md §10.3 requires an
	// auto-join to be explainable, and the panel renders exactly that in the
	// member's title attribute.
	var chans []map[string]any
	for _, raw := range asMaps(b["spaces"]) {
		c := pick(raw, channelFields)
		var members []map[string]any
		for _, m := range asMaps(raw["members"]) {
			members = append(members, pick(m, memberFields))
		}
		if members != nil {
			c["members"] = members
		}
		chans = append(chans, c)
	}
	if chans != nil {
		out["spaces"] = chans
	}
	return out
}

func trimPanelAgent(raw map[string]any) map[string]any {
	l := pick(raw, agentFields)
	if raw["status"] == core.StatusUnreachable || raw["status"] == string(core.StatusUnreachable) {
		if advice, ok := raw["wake"].(string); ok && advice != "" {
			l["wake"] = advice
		}
	}
	if sessions := asMap(raw["sessions"]); sessions != nil {
		l["sessions"] = pick(sessions, []string{"host_id", "primary", "aliases", "current", "guessed", "app_thread"})
	}
	var slots []map[string]any
	for _, s := range asMaps(raw["slots"]) {
		slots = append(slots, pick(s, slotFields))
	}
	if slots != nil {
		l["slots"] = slots
	}
	return l
}

func extractMessages(box any) []map[string]any {
	var raw any
	if m := asMap(box); m != nil {
		raw = m["messages"]
	} else {
		raw = box
	}
	var out []map[string]any
	for _, m := range asMaps(raw) {
		view := pick(m, msgFields)
		if m["state"] == core.MsgStateQueued || m["response_window_s"] != nil {
			view["deadline"] = m["deadline"]
		}
		out = append(out, view)
	}
	return out
}

// asMap accepts either the named type or a bare map.
func asMap(v any) map[string]any {
	switch m := v.(type) {
	case core.Result:
		return m
	case map[string]any:
		return m
	}
	return nil
}

func pick(m map[string]any, keys []string) map[string]any {
	out := map[string]any{}
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil && v != "" {
			out[k] = v
		}
	}
	return out
}

// asMaps normalises the several shapes a slice of records arrives in: typed
// slices from core, []any after a JSON round-trip: without reflection.
func asMaps(v any) []map[string]any {
	switch s := v.(type) {
	case []map[string]any:
		return s
	case []core.Result:
		out := make([]map[string]any, 0, len(s))
		for _, r := range s {
			out = append(out, r)
		}
		return out
	case []any:
		out := make([]map[string]any, 0, len(s))
		for _, e := range s {
			if m, ok := e.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}
