// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"slices"
	"time"
)

// OpAntigravityQuotaContact binds unread mail to an observed quota episode.
const OpAntigravityQuotaContact = "antigravity_quota_contact"

// OpAntigravityQuotaRetry reserves a single wake against an observed quota
// row. A coordinator override carries its authenticated actor in AgentID.
const OpAntigravityQuotaRetry = "antigravity_quota_retry"

// AntigravityQuotaAttempt is the last reservation for a verified binding and journal row.
type AntigravityQuotaAttempt struct {
	Serial, Binding, Step uint64
	At, ResetAt, FailedAt time.Time
	Actor                 string
}

func (s *State) admitAntigravityQuotaRetry(op *Op) error {
	if op.AgentID != "" {
		if actor := s.Agents[op.AgentID]; actor == nil || !actor.IsCoordinator() {
			return ErrNotCoordinator
		}
	}
	l := s.Agents[op.To]
	if l == nil || l.Retired() || l.AntigravityBindingSerial == 0 ||
		!LooksLikeThreadID(op.SessionID) || l.CurrentSession != op.SessionID || op.QuotaResetAt.IsZero() {
		return errf("E_BAD_QUOTA_RETRY", "inspect the active Antigravity binding with diagnose_wake",
			"the quota retry does not match a verified conversation")
	}
	return nil
}

func (s *State) applyAntigravityQuotaRetry(op *Op, now time.Time) (Result, []Event, error) {
	l := s.Agents[op.To]
	if l == nil {
		return nil, nil, errf("E_NO_AGENT", "inspect the quota retry's target", "quota retry recipient is missing")
	}
	actor := op.AgentID
	if previous := l.AntigravityQuotaAttempt; actor == "" && previous != nil &&
		previous.Binding == l.AntigravityBindingSerial && previous.Step == op.AntigravityStep &&
		previous.ResetAt.Equal(op.QuotaResetAt) && previous.FailedAt.Equal(op.QuotaFailedAt) {
		// Automatic retries still preserve the one explicit override for this row.
		actor = previous.Actor
	}
	l.AntigravityQuotaAttempt = &AntigravityQuotaAttempt{
		Serial: s.Serial + 1, Binding: l.AntigravityBindingSerial, Step: op.AntigravityStep,
		At: now, ResetAt: op.QuotaResetAt, FailedAt: op.QuotaFailedAt, Actor: actor,
	}
	events := []Event{{Type: "antigravity.quota_retry", Agent: l.ID, Data: map[string]any{
		"requested_by": op.AgentID,
	}}}
	s.finish(&events, now)
	return Result{"ok": true, "retry_serial": s.Serial}, events, nil
}

// AntigravityQuota groups bound conversations on one host by their measured
// reset epoch. The journal does not provide a verified account identifier.
type AntigravityQuota struct {
	Host    string
	ResetAt time.Time
	Seats   []string
}

func (s *State) admitAntigravityQuotaContact(op *Op) error {
	m := s.Messages[op.MsgSerial]
	if m == nil || m.State != MsgStatePending || m.Consumed || !m.ContactEligible() {
		return errf("E_BAD_CONTACT", "attach unread eligible mail to the observed quota failure", "invalid quota source")
	}
	l := s.Agents[m.To]
	if l == nil || l.Retired() || l.Agent == nil || l.Agent.HostID == "" || l.AntigravityBindingSerial == 0 ||
		!LooksLikeThreadID(op.SessionID) || l.CurrentSession != op.SessionID || op.QuotaResetAt.IsZero() {
		return errf("E_BAD_CONTACT", "observe a reset time on the current Antigravity binding", "invalid quota evidence")
	}
	return nil
}

func (s *State) applyAntigravityQuotaContact(op *Op, now time.Time) (Result, []Event, error) {
	m := s.Messages[op.MsgSerial]
	if m == nil {
		return nil, nil, ErrNoMessage(op.MsgSerial, 0)
	}
	l := s.Agents[m.To]
	if l == nil || l.Agent == nil {
		return nil, nil, errf("E_BAD_CONTACT", "inspect the quota episode's recipient", "quota recipient is missing")
	}
	host := l.Agent.HostID
	for _, c := range s.Contacts {
		if q := c.Quota; q != nil && q.Host == host && q.ResetAt.Equal(op.QuotaResetAt) {
			return s.joinAntigravityQuota(c, m, now)
		}
	}
	c := &ContactEscalation{
		Reason: ContactAntigravityQuota, Serial: s.Serial + 1, Recipient: m.To,
		OldestSerial: m.Serial, HighWater: m.Serial, Count: 1, WindowStart: now,
		Quota: &AntigravityQuota{Host: host, ResetAt: op.QuotaResetAt, Seats: []string{m.To}},
	}
	return s.recordNewContact(c, m, nil, now)
}

func (s *State) joinAntigravityQuota(c *ContactEscalation, m *Message, now time.Time) (Result, []Event, error) {
	if m.ContactEscalatedAt == c.Serial {
		return Result{"ok": true, "contact_serial": c.Serial, "deduplicated": true}, nil, nil
	}
	q := *c.Quota
	if !slices.Contains(q.Seats, m.To) {
		q.Seats = append(slices.Clone(q.Seats), m.To)
		slices.Sort(q.Seats)
		c.Quota = &q
	}
	return s.extendContact(c, m, now)
}
