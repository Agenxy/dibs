// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "time"

// OpAntigravityApprovalContact associates unread mail with a measured step.
const OpAntigravityApprovalContact = "antigravity_approval_contact"

// OpAntigravityApprovalCleared records a positive observation of changed work.
const OpAntigravityApprovalCleared = "antigravity_approval_cleared"

// AntigravityApprovalReminder belongs to the historical approval-contact fold.
const AntigravityApprovalReminder = 24 * time.Hour

// AntigravityApproval identifies the step for this contact episode. The
// contact recipient supplies the agent identity. ClearedAt is evidence about
// the blocker itself, distinct from resolution when the source mail is read.
type AntigravityApproval struct {
	Conversation string    `json:"conversation"`
	Step         uint64    `json:"step"`
	ClearedAt    time.Time `json:"cleared_at,omitzero"`
}

// AntigravityApprovalAlert retains the last observed step for this binding
// after the contact's independently retained details have been pruned.
type AntigravityApprovalAlert struct {
	BindingSerial uint64
	Step          uint64
	ContactSerial uint64
}

// LatestAntigravityApproval returns the latest approval episode for this
// incarnation and conversation, including a cleared or already posted one.
func (s *State) LatestAntigravityApproval(agent, conversation string) *ContactEscalation {
	l := s.Agents[agent]
	if l == nil {
		return nil
	}
	var latest *ContactEscalation
	for _, c := range s.Contacts {
		if c.Recipient == agent && c.Serial > l.CreatedSerial && c.Approval != nil &&
			c.Approval.Conversation == conversation && (latest == nil || c.Serial > latest.Serial) {
			latest = c
		}
	}
	return latest
}

func (s *State) admitAntigravityApprovalContact(op *Op) error {
	if op.Kind == OpAntigravityApprovalCleared {
		if c := s.Contacts[op.ContactSerial]; c == nil || c.Approval == nil {
			return errf("E_BAD_CONTACT", "clear a recorded Antigravity approval episode", "invalid approval contact")
		}
		return nil
	}
	m := s.Messages[op.MsgSerial]
	if m == nil || m.State != MsgStatePending || m.Consumed || !m.ContactEligible() {
		return errf("E_BAD_CONTACT", "attach unread eligible mail to the observed approval", "invalid approval source")
	}
	l := s.Agents[m.To]
	if l == nil || l.Retired() || l.AntigravityBindingSerial == 0 || !LooksLikeThreadID(op.SessionID) ||
		!l.SessionIsCurrent(op.SessionID) {
		return errf("E_BAD_CONTACT", "observe the recipient's current Antigravity conversation", "invalid approval binding")
	}
	return nil
}

func (s *State) applyAntigravityApprovalContact(op *Op, now time.Time) (Result, []Event, error) {
	m := s.Messages[op.MsgSerial]
	if m == nil {
		return nil, nil, errf("E_NO_MESSAGE", "inspect the original unread mail", "message %d is gone", op.MsgSerial)
	}
	c := s.LatestAntigravityApproval(m.To, op.SessionID)
	if op.ContactOnce {
		l := s.Agents[m.To]
		previous := l.AntigravityApprovalAlert
		if previous != nil && previous.BindingSerial == l.AntigravityBindingSerial && previous.Step == op.AntigravityStep {
			return s.joinKnownAntigravityApproval(l, previous, m, now)
		}
		if previous == nil && c != nil && c.Serial > l.AntigravityBindingSerial && c.Approval.Step == op.AntigravityStep {
			// Carry forward the existing step when the older receipt survives.
			previous = &AntigravityApprovalAlert{l.AntigravityBindingSerial, c.Approval.Step, c.Serial}
			return s.joinKnownAntigravityApproval(l, previous, m, now)
		}
		l.AntigravityApprovalAlert = &AntigravityApprovalAlert{l.AntigravityBindingSerial, op.AntigravityStep, s.Serial + 1}
	} else if sameApprovalWindow(c, op.AntigravityStep, now) {
		if m.ContactEscalatedAt == c.Serial {
			return Result{"ok": true, "contact_serial": c.Serial, "deduplicated": true}, nil, nil
		}
		return s.joinAntigravityApproval(c, m, now)
	}
	newContact := &ContactEscalation{
		Reason: ContactAntigravityApproval, Serial: s.Serial + 1, Recipient: m.To,
		OldestSerial: m.Serial, HighWater: m.Serial, Count: 1, WindowStart: now,
		Approval: &AntigravityApproval{Conversation: op.SessionID, Step: op.AntigravityStep},
	}
	return s.recordNewContact(newContact, m, c, now)
}

func (s *State) joinKnownAntigravityApproval(
	l *Agent, previous *AntigravityApprovalAlert, m *Message, now time.Time,
) (Result, []Event, error) {
	c := s.Contacts[previous.ContactSerial]
	if c != nil && m.ContactEscalatedAt != c.Serial && (c.ResolvedAt.IsZero() || !c.NotifiedAt.IsZero()) {
		l.AntigravityApprovalAlert = previous
		return s.joinAntigravityApproval(c, m, now)
	}
	var events []Event
	if l.AntigravityApprovalAlert == nil {
		l.AntigravityApprovalAlert = previous
		s.finish(&events, now)
	}
	return Result{"ok": true, "contact_serial": previous.ContactSerial, "deduplicated": true}, events, nil
}

func (s *State) joinAntigravityApproval(c *ContactEscalation, m *Message, now time.Time) (Result, []Event, error) {
	if !c.ResolvedAt.IsZero() {
		// The earlier cohort was read. Keep the posting receipt.
		c.ResolvedAt = time.Time{}
		c.Count, c.OldestSerial, c.HighWater = 0, m.Serial, m.Serial
	}
	return s.extendContact(c, m, now)
}

func sameApprovalWindow(c *ContactEscalation, step uint64, now time.Time) bool {
	if c == nil || c.Approval.Step != step || !c.Approval.ClearedAt.IsZero() {
		return false
	}
	if c.NotifiedAt.IsZero() {
		return c.ResolvedAt.IsZero()
	}
	return now.Before(c.NotifiedAt.Add(AntigravityApprovalReminder))
}

func (s *State) applyAntigravityApprovalCleared(op *Op, now time.Time) (Result, []Event, error) {
	c := s.Contacts[op.ContactSerial]
	if c == nil || c.Approval == nil {
		return nil, nil, errf("E_BAD_CONTACT", "clear a recorded Antigravity approval episode", "invalid approval contact")
	}
	if !c.Approval.ClearedAt.IsZero() {
		return Result{"ok": true, "deduplicated": true}, nil, nil
	}
	approval := *c.Approval
	approval.ClearedAt = now
	c.Approval = &approval
	if c.ResolvedAt.IsZero() {
		return s.applyContactResolved(op, now)
	}
	var events []Event
	s.finish(&events, now)
	return Result{"ok": true}, events, nil
}
