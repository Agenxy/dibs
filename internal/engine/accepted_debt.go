// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"fmt"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

const acceptedDebtWarning = "agent.accepted_debt_warning"

// An advisory episode is derived from the open obligations. Check-in re-arms
// discovery after a restart or when a coordinator becomes available.
type acceptedDebtEpisode struct {
	created uint64
	seen    map[string]bool
}

func (e *Engine) observeAcceptedDebt(l *core.Agent, observer string, now time.Time) {
	if l == nil || l.Retired() {
		return
	}
	limit := e.state.Limits.AcceptedDebtLimit()
	count := e.state.AcceptedDebtCount(l.ID)
	if count < limit-limit/5 {
		delete(e.acceptedDebtEpisodes, l.ID)
		return
	}
	episode := e.acceptedDebtEpisodes[l.ID]
	if episode.created != l.CreatedSerial || episode.seen == nil {
		episode = acceptedDebtEpisode{created: l.CreatedSerial, seen: map[string]bool{}}
	}
	coordinator := e.stalledWorkCoordinator(l.ID, observer)
	for _, to := range []string{l.ID, coordinator} {
		if to == "" || episode.seen[to] {
			continue
		}
		episode.seen[to] = true
		text := fmt.Sprintf("Accepted capacity for %q. %d of %d requests remain open.", l.Name, count, limit)
		if to == l.ID {
			text += " Call check_in() for owed_work and respond(done) on completed requests."
		} else {
			text += " Ask the worker to review owed_work in check_in() and close completed requests."
		}
		e.pushNoticeKind(to, text, e.state.Serial, 0, true, now, acceptedDebtWarning)
		e.coalesceEventWake(core.Event{
			Type: acceptedDebtWarning, Agent: "dibs", To: to, Serial: e.state.Serial, TS: now,
			Data: map[string]any{"from": "dibs", "msg_type": "notice"},
		})
	}
	if e.acceptedDebtEpisodes == nil {
		e.acceptedDebtEpisodes = map[string]acceptedDebtEpisode{}
	}
	e.acceptedDebtEpisodes[l.ID] = episode
}

func (e *Engine) observeAcceptedDebtEvents(events []core.Event, now time.Time) {
	for _, event := range events {
		switch event.Type {
		case "message.queued", "message.approved", "message.done", "message.declined", "message.withdrawn", "message.adopted":
			if id, ok := event.Data["msg_serial"].(uint64); ok {
				if m := e.state.Messages[id]; m != nil && (m.QueueDebt || event.Type == "message.withdrawn") {
					e.observeAcceptedDebt(e.state.Agents[m.To], "", now)
				}
			}
		case "agent.closed":
			delete(e.acceptedDebtEpisodes, event.Agent)
		}
	}
}

func (e *Engine) observeAcceptedDebtCheckpoint(actor *core.Agent, now time.Time) {
	e.observeAcceptedDebt(actor, "", now)
	if actor.IsCoordinator() {
		for _, id := range sortedAgentIDs(e.state) {
			if id != actor.ID {
				e.observeAcceptedDebt(e.state.Agents[id], actor.ID, now)
			}
		}
	}
}
