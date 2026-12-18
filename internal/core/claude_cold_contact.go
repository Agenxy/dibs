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

const claudeColdReceiptLimit = 64

// ClaudeColdSeat is the recorded binding observed on the session's host.
// An incarnation or session change invalidates the observation.
type ClaudeColdSeat struct {
	Agent         string `json:"agent"`
	HostID        string `json:"host_id,omitempty"`
	CreatedSerial uint64 `json:"created_serial"`
	Session       string `json:"session"`
	AppSession    string `json:"app_session"`
}

// ClaudeColdContact groups one uninterrupted outage, independent of mail
// retention. Notices records the initial offer and at most one reminder.
type ClaudeColdContact struct {
	Serial  uint64
	Since   time.Time
	Seats   []ClaudeColdSeat
	Notices []uint64
	// Keep the source watermark after older posting receipts age out.
	LastAskSerial uint64   `json:",omitempty"`
	AskNotices    []uint64 `json:",omitempty"`
}

// IncludesNotice recognizes a posting receipt without claiming human visibility.
func (c *ClaudeColdContact) IncludesNotice(serial uint64) bool {
	return c != nil && (slices.Contains(c.Notices, serial) || slices.Contains(c.AskNotices, serial))
}

// Seat returns the observed app binding for this exact current seat.
func (c *ClaudeColdContact) Seat(a *Agent, session string) (ClaudeColdSeat, bool) {
	if c != nil && !a.Retired() {
		for _, seat := range c.Seats {
			if seat.Agent == a.ID && seat.CreatedSerial == a.CreatedSerial && seat.Session == session && seat.matchesHost(a) {
				return seat, true
			}
		}
	}
	return ClaudeColdSeat{}, false
}

func (seat ClaudeColdSeat) matchesHost(a *Agent) bool {
	return seat.HostID == "" || a.Agent != nil && a.Agent.HostID == seat.HostID
}

func (s *State) admitClaudeCold(op *Op) error {
	switch op.Kind {
	case OpClaudeColdObserved:
		return s.admitClaudeColdRoster(op)
	case OpClaudeColdNotified:
		return s.admitClaudeColdNotice(op)
	}
	return nil
}

func (s *State) admitClaudeColdNotice(op *Op) error {
	c := s.ColdClaudeContact
	if c != nil && c.Serial == op.ContactSerial {
		if op.MsgSerial == 0 && len(c.Notices) < 2 || s.claudeColdAsk(c, op.MsgSerial) {
			return nil
		}
	}
	return errf("E_BAD_CONTACT", "inspect the current board contact", "invalid Claude Desktop contact notice")
}

func (s *State) claudeColdAsk(c *ClaudeColdContact, serial uint64) bool {
	m := s.Messages[serial]
	if m == nil || serial <= max(c.Serial, c.LastAskSerial) || m.State != MsgStatePending ||
		m.Consumed || !m.ContactEligible() || (m.Type != MsgQuestion && m.Type != MsgRequest) {
		return false
	}
	a := s.Agents[m.To]
	if a.Retired() {
		return false
	}
	for _, seat := range c.Seats {
		if seat.Agent == a.ID && seat.CreatedSerial == a.CreatedSerial &&
			a.SessionIsCurrent(seat.Session) && seat.matchesHost(a) {
			return true
		}
	}
	return false
}

func (s *State) admitClaudeColdRoster(op *Op) error {
	if op.ColdClaudeSince.IsZero() || len(op.ColdClaudeSeats) > len(s.Agents) {
		return errf("E_BAD_CONTACT", "record a time and one observation per seat", "invalid Claude Desktop observation")
	}
	for i, seat := range op.ColdClaudeSeats {
		a := s.Agents[seat.Agent]
		if a == nil || a.Retired() || a.CreatedSerial != seat.CreatedSerial ||
			!seat.matchesHost(a) || !LooksLikeThreadID(seat.Session) || !a.SessionIsCurrent(seat.Session) ||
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

func (s *State) applyClaudeColdNotified(op *Op, now time.Time) (Result, []Event, error) {
	c := s.ColdClaudeContact
	if c == nil || c.Serial != op.ContactSerial || (op.MsgSerial == 0 && len(c.Notices) >= 2) {
		return Result{"changed": false}, nil, nil
	}
	if op.MsgSerial == 0 {
		c.Notices = append(c.Notices, s.Serial+1)
	} else {
		c.LastAskSerial = op.MsgSerial
		if len(c.AskNotices) >= claudeColdReceiptLimit {
			c.AskNotices = c.AskNotices[1:]
		}
		c.AskNotices = append(c.AskNotices, s.Serial+1)
	}
	evs := []Event{{Type: "contact.claude_desktop_offered", Data: map[string]any{"contact_serial": c.Serial}}}
	serial := s.finish(&evs, now)
	return Result{"notice_serial": serial}, evs, nil
}
