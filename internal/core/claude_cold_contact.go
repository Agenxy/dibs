// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"slices"
	"strings"
	"time"
)

// Cold Claude Desktop observations and grouped notices are daemon-authored.
const (
	OpClaudeColdObserved = "claude_cold_observed"
	OpClaudeColdNotified = "claude_cold_notified"
)

// ClaudeColdSeat is the recorded binding the daemon observed on its own host.
// An incarnation or session change invalidates the observation.
type ClaudeColdSeat struct {
	Agent         string `json:"agent"`
	CreatedSerial uint64 `json:"created_serial"`
	Session       string `json:"session"`
	AppSession    string `json:"app_session"`
}

// ClaudeColdContact groups one uninterrupted outage, independent of mail
// retention. Notices counts the initial delivery and at most one reminder.
type ClaudeColdContact struct {
	Serial  uint64
	Since   time.Time
	Seats   []ClaudeColdSeat
	Notices int
}

func (s *State) admitClaudeCold(op *Op) error {
	switch op.Kind {
	case OpClaudeColdObserved:
		return s.admitClaudeColdRoster(op)
	case OpClaudeColdNotified:
		c := s.ColdClaudeContact
		reporter := s.AgentByToken(op.Token)
		if c == nil || c.Serial != op.MsgSerial || c.Notices >= 2 || reporter == nil || reporter.Nonce != DibsNonce ||
			op.MsgType != MsgNotify || op.Body == "" || len(op.Body) > s.Limits.MaxBodyBytes {
			return errf("E_BAD_CONTACT", "inspect the current board contact", "invalid Claude Desktop contact notice")
		}
	}
	return nil
}

func (s *State) admitClaudeColdRoster(op *Op) error {
	if op.ColdClaudeSince.IsZero() || len(op.ColdClaudeSeats) > s.Limits.MaxAgents {
		return errf("E_BAD_CONTACT", "record a time and one observation per seat", "invalid Claude Desktop observation")
	}
	for i, seat := range op.ColdClaudeSeats {
		a := s.Agents[seat.Agent]
		if a == nil || a.Retired() || a.CreatedSerial != seat.CreatedSerial ||
			!LooksLikeThreadID(seat.Session) || !a.SessionIsCurrent(seat.Session) ||
			!strings.HasPrefix(seat.AppSession, "local_") || len(seat.AppSession) > s.Limits.MaxIDBytes ||
			(i > 0 && op.ColdClaudeSeats[i-1].Agent >= seat.Agent) {
			return errf("E_BAD_CONTACT", "record sorted current Claude Desktop bindings", "invalid cold seat %q", seat.Agent)
		}
	}
	return nil
}

func (s *State) applyClaudeColdObserved(op *Op, now time.Time) (Result, []Event, error) {
	c := s.ColdClaudeContact
	if c == nil && len(op.ColdClaudeSeats) == 0 ||
		c != nil && slices.Equal(c.Seats, op.ColdClaudeSeats) {
		return Result{"changed": false}, nil, nil
	}
	switch {
	case len(op.ColdClaudeSeats) == 0:
		s.ColdClaudeContact = nil
	case c == nil:
		s.ColdClaudeContact = &ClaudeColdContact{
			Serial: s.Serial + 1, Since: op.ColdClaudeSince, Seats: slices.Clone(op.ColdClaudeSeats),
		}
	default:
		c.Seats = slices.Clone(op.ColdClaudeSeats)
	}
	evs := []Event{{Type: "contact.claude_desktop_changed", Data: map[string]any{"count": len(op.ColdClaudeSeats)}}}
	s.finish(&evs, now)
	return Result{"changed": true}, evs, nil
}

func (s *State) applyClaudeColdNotified(actor *Agent, op *Op, now time.Time) (Result, []Event, error) {
	send := *op
	send.RequestPriority = "high"
	result, events, err := s.applySend(actor, &send, now)
	if serial, ok := result["msg_serial"].(uint64); err == nil && ok && events != nil {
		s.Messages[serial].ClaudeColdContactSerial = s.ColdClaudeContact.Serial
		s.ColdClaudeContact.Notices++
	}
	return result, events, err
}
