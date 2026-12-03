// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "time"

// OpenMailboxFullEpisode is independent of the reachability contact attached
// to any one message. Reading or replacing that message may leave capacity full.
func (s *State) OpenMailboxFullEpisode(recipient string) *ContactEscalation {
	for _, c := range s.Contacts {
		if c.Reason == ContactMailboxEpisode && c.Recipient == recipient && c.ResolvedAt.IsZero() {
			return c
		}
	}
	return nil
}

func (s *State) admitMailboxFullEpisode(op *Op) error {
	m := s.Messages[op.MsgSerial]
	if m == nil || m.Type == MsgNotify || !s.UnreadMailboxMail(m, m.To) ||
		s.MailboxCapacity(m.To).Depth < s.Limits.MaxMailboxDepth {
		return errf("E_BAD_CONTACT", "record capacity contacts only for a full unread mailbox",
			"invalid full-mailbox episode")
	}
	if op.To != "" {
		c := s.Agents[op.To]
		if c.Retired() || !c.IsCoordinator() || op.To == m.To {
			return errf("E_BAD_CONTACT", "route capacity contacts to the recipient and a coordinator",
				"invalid capacity coordinator")
		}
	}
	return nil
}

func (s *State) applyMailboxFullEpisode(op *Op, now time.Time) (Result, []Event, error) {
	m := s.Messages[op.MsgSerial]
	if m == nil {
		return nil, nil, errf("E_NO_MESSAGE", "inspect unread mail before escalating", "message %d is gone", op.MsgSerial)
	}
	if c := s.OpenMailboxFullEpisode(m.To); c != nil {
		return Result{"ok": true, "deduplicated": true, "contact_serial": c.Serial}, nil, nil
	}
	c := &ContactEscalation{
		Reason: ContactMailboxEpisode, MailboxFull: true, Serial: s.Serial + 1, Recipient: m.To,
		OldestSerial: m.Serial, HighWater: m.Serial, Count: 1, WindowStart: now,
	}
	if s.Contacts == nil {
		s.Contacts = map[uint64]*ContactEscalation{}
	}
	s.Contacts[c.Serial] = c
	data := map[string]any{"contact_serial": c.Serial, "from": "dibs", "msg_type": "notice"}
	evs := []Event{{Type: "mailbox.full", Agent: m.To, To: m.To, Data: data}}
	if op.To != "" {
		evs = append(evs, Event{Type: "mailbox.full", Agent: m.To, To: op.To, Data: data})
	}
	for _, serial := range sortedKeys(s.Contacts) {
		previous := s.Contacts[serial]
		if previous != c && previous.MailboxFull && previous.Recipient == m.To && previous.ResolvedAt.IsZero() {
			previous.ResolvedAt = now
			evs = append(evs, Event{Type: "contact.resolved", Agent: m.To, Data: map[string]any{"contact_serial": serial}})
		}
	}
	s.finish(&evs, now)
	return Result{"ok": true, "contact_serial": c.Serial}, evs, nil
}
