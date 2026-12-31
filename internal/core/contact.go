// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "time"

func (s *State) applyContactEvidence(op *Op, now time.Time) (Result, []Event, error) {
	switch op.Kind {
	case OpContactJoin:
		return s.applyContactJoin(op, now)
	case OpContactNotified:
		return s.applyContactNotified(op, now)
	case OpContactResolved:
		return s.applyContactResolved(op, now)
	case OpClaudeColdObserved:
		return s.applyClaudeColdObserved(op, now)
	case OpClaudeColdNotified:
		return s.applyClaudeColdNotified(op, now)
	default:
		return s.applyContactEscalate(op, now)
	}
}

// ContactWindow is the minimum spacing between human contact escalations for
// one recipient. The fold keeps every eligible source within the window in one
// bounded summary, without copying a participant's body into a system notice.
const ContactWindow = 10 * time.Minute

// ContactReason records the daemon's evidence class without transcript content.
type ContactReason string

// Known diagnoses for unconfirmed native app delivery.
const (
	ContactTurnsEnded             ContactReason = "codex_turns_ended"
	ContactCompactionFailed       ContactReason = "codex_compaction_failed"
	ContactContextFull            ContactReason = "codex_context_full"
	ContactQueueStateUnknown      ContactReason = "codex_queue_state_unknown"
	ContactQueueInterrupted       ContactReason = "codex_queue_interrupted"
	ContactClaudeUnavailable      ContactReason = "claude_desktop_unreachable"
	ContactAntigravityApproval    ContactReason = "antigravity_command_approval"
	ContactAntigravityQuota       ContactReason = "antigravity_model_quota"
	ContactAntigravityUnavailable ContactReason = "antigravity_model_unavailable"
	ContactHeadlessHosted         ContactReason = "headless_hosted"
	ContactVouchedParentHosted    ContactReason = "vouched_parent_hosted"
	ContactMailboxEpisode         ContactReason = "mailbox_full_episode"
)

// ContactEscalation is replayable proof that delivery remained unconfirmed and Dibs
// asked for help reaching it. NotifiedAt means an OS posting receipt arrived;
// merely queuing or attempting a notification is not that proof.
type ContactEscalation struct {
	Reason       ContactReason `json:"reason,omitempty"`
	HostAgent    string        `json:"host_agent,omitempty"`
	MailboxFull  bool          `json:"mailbox_full,omitempty"`
	Serial       uint64        `json:"serial"`
	Recipient    string        `json:"recipient"`
	OldestSerial uint64        `json:"oldest_serial"`
	HighWater    uint64        `json:"high_water"`
	Count        int           `json:"count"`
	WindowStart  time.Time     `json:"window_start"`
	NotifiedAt   time.Time     `json:"notified_at,omitzero"`
	ResolvedAt   time.Time     `json:"resolved_at,omitzero"`

	// Approval metadata stays in the fold and snapshot.
	Approval *AntigravityApproval `json:"-"`
	Quota    *AntigravityQuota    `json:"-"`

	BindingScoped bool `json:"-"` // sender receipts are projected from the source message
}

// OpenVouchedParent resolves the parent that proved this child's lineage.
// A later incarnation reusing the same ID did not issue the child's vouch.
func (s *State) OpenVouchedParent(child *Agent) *Agent {
	if child.Retired() || !child.ParentProven {
		return nil
	}
	parent := s.Agents[child.Parent]
	if parent.Retired() || parent.Status == StatusArchived || !child.vouchedBy(parent) {
		return nil
	}
	return parent
}

func (s *State) latestContact(recipient string) *ContactEscalation {
	var latest *ContactEscalation
	for _, c := range s.Contacts {
		if c.Approval == nil && c.Quota == nil && c.Reason != ContactMailboxEpisode && c.Recipient == recipient &&
			(latest == nil || c.Serial > latest.Serial) {
			latest = c
		}
	}
	return latest
}

func admitContactReason(op *Op) error {
	if op.Kind == OpContactEscalate && op.ContactReason == "" {
		return nil
	}
	if op.Kind == OpContactHosted && op.To != "" && !op.ContactMailboxFull &&
		(op.ContactReason == "" || op.ContactReason == ContactVouchedParentHosted) {
		return nil
	}
	if op.Kind == OpContactDiagnosed && !op.ContactMailboxFull {
		switch op.ContactReason {
		case ContactTurnsEnded, ContactCompactionFailed, ContactContextFull,
			ContactQueueStateUnknown, ContactQueueInterrupted, ContactClaudeUnavailable,
			ContactAntigravityApproval, ContactAntigravityUnavailable:
			return nil
		case ContactHeadlessHosted, ContactVouchedParentHosted, ContactMailboxEpisode, ContactAntigravityQuota:
			// Each is recorded by its own operation, with its route.
		}
	}
	return errf("E_BAD_CONTACT", "record a known daemon diagnosis on its versioned contact operation",
		"invalid contact reason")
}

func (s *State) applyContactEscalate(op *Op, now time.Time) (Result, []Event, error) {
	m := s.Messages[op.MsgSerial]
	if m == nil {
		return nil, nil, errf("E_NO_MESSAGE", "inspect pending mail before escalating", "message %d is gone", op.MsgSerial)
	}
	if id := s.existingContactFor(m, op.ContactMailboxFull); id != 0 {
		return Result{"ok": true, "deduplicated": true, "contact_serial": id}, nil, nil
	}
	var reason ContactReason
	if op.Kind == OpContactDiagnosed {
		reason = op.ContactReason
	}
	if op.ContactBinding != nil {
		return s.applyBindingContact(op, m, reason, now)
	}
	c := s.latestContact(m.To)
	host := ""
	if op.Kind == OpContactHosted {
		reason = ContactHeadlessHosted
		if op.ContactReason == ContactVouchedParentHosted {
			reason = op.ContactReason
		}
		host = op.To
	}
	// An unposted contact remains one outstanding plea for help. A quiet
	// desktop or absent relay must not produce a new alert every ten minutes.
	changedRoute := c != nil && c.HostAgent != host && !c.MailboxFull && !op.ContactMailboxFull
	if changedRoute || needsNewContact(c, op.ContactMailboxFull, now) {
		var previous *ContactEscalation
		if changedRoute {
			previous = c
		}
		c = &ContactEscalation{
			Reason: reason, HostAgent: host, MailboxFull: op.ContactMailboxFull, Serial: s.Serial + 1,
			Recipient: m.To, OldestSerial: m.Serial, HighWater: m.Serial, Count: 1, WindowStart: now,
		}
		return s.recordNewContact(c, m, previous, now)
	}
	if c.Reason == "" {
		c.Reason = reason
	}
	return s.extendContact(c, m, now)
}

func (s *State) extendContact(c *ContactEscalation, m *Message, now time.Time) (Result, []Event, error) {
	c.Count++
	if m.Serial < c.OldestSerial {
		c.OldestSerial = m.Serial
	}
	if m.Serial > c.HighWater {
		c.HighWater = m.Serial
	}
	m.ContactEscalatedAt = c.Serial
	// A coalesced count is state. It needs a ledger serial even though it should
	// not send a second human notification in this window.
	var ev []Event
	s.finish(&ev, now)
	return Result{"ok": true, "contact_serial": c.Serial, "coalesced": true}, ev, nil
}

func (s *State) recordNewContact(
	c *ContactEscalation, m *Message, previous *ContactEscalation, now time.Time,
) (Result, []Event, error) {
	if s.Contacts == nil {
		s.Contacts = map[uint64]*ContactEscalation{}
	}
	s.Contacts[c.Serial] = c
	to := c.HostAgent
	if to == "" {
		for _, id := range sortedKeys(s.Agents) {
			l := s.Agents[id]
			if id != m.To && !l.Retired() && l.IsCoordinator() {
				to = id
				break
			}
		}
	}
	ev := []Event{{Type: "contact.escalated", Agent: m.To, To: to, Data: map[string]any{
		"contact_serial": c.Serial, "msg_serial": m.Serial,
	}}}
	if c.MailboxFull {
		ev[0].Data["mailbox_full"] = true
	}
	if c.Reason == ContactVouchedParentHosted {
		ev[0].Data["vouched_parent"] = c.HostAgent
	} else if c.HostAgent != "" {
		ev[0].Data["headless_host"] = c.HostAgent
	}
	if previous != nil && previous.ResolvedAt.IsZero() {
		previous.ResolvedAt = now
		ev = append(ev, Event{
			Type: "contact.resolved", Agent: previous.Recipient,
			Data: map[string]any{"contact_serial": previous.Serial},
		})
	}
	s.finish(&ev, now)
	m.ContactEscalatedAt = c.Serial
	return Result{"ok": true, "contact_serial": c.Serial, "coalesced": false}, ev, nil
}

func (s *State) applyContactNotified(op *Op, now time.Time) (Result, []Event, error) {
	c := s.Contacts[op.ContactSerial]
	if c == nil {
		return nil, nil, errf("E_NO_CONTACT", "read the outstanding contact notices", "contact %d is gone", op.ContactSerial)
	}
	if !c.NotifiedAt.IsZero() {
		return Result{"ok": true, "deduplicated": true}, nil, nil
	}
	c.NotifiedAt = now
	ev := []Event{{
		Type: "contact.notified", Agent: c.Recipient,
		Data: map[string]any{"contact_serial": c.Serial},
	}}
	s.finish(&ev, now)
	return Result{"ok": true, "contact_serial": c.Serial}, ev, nil
}

func (s *State) applyContactResolved(op *Op, now time.Time) (Result, []Event, error) {
	c := s.Contacts[op.ContactSerial]
	if c == nil {
		return nil, nil, errf("E_NO_CONTACT", "read the outstanding contact notices", "contact %d is gone", op.ContactSerial)
	}
	if !c.ResolvedAt.IsZero() {
		return Result{"ok": true, "deduplicated": true}, nil, nil
	}
	c.ResolvedAt = now
	ev := []Event{{
		Type: "contact.resolved", Agent: c.Recipient,
		Data: map[string]any{"contact_serial": c.Serial},
	}}
	s.finish(&ev, now)
	return Result{"ok": true, "contact_serial": c.Serial}, ev, nil
}

func (s *State) existingContactFor(m *Message, mailboxFull bool) uint64 {
	if m.ContactEscalatedAt == 0 {
		return 0
	}
	if !mailboxFull {
		return m.ContactEscalatedAt
	}
	c := s.Contacts[m.ContactEscalatedAt]
	if c != nil && c.MailboxFull && c.ResolvedAt.IsZero() {
		return c.Serial
	}
	return 0
}

func needsNewContact(c *ContactEscalation, mailboxFull bool, now time.Time) bool {
	return c == nil || c.MailboxFull != mailboxFull || !c.ResolvedAt.IsZero() || (!c.NotifiedAt.IsZero() &&
		(now.Before(c.WindowStart) || !now.Before(c.WindowStart.Add(ContactWindow))))
}
