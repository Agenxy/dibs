// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "time"

const defaultAcceptedDebtLimit = 1024

// MailboxCapacity describes the unread admission budget and the separate
// accepted-work limit. Announced FYIs remain readable.
type MailboxCapacity struct {
	Depth                int    `json:"depth"`
	Limit                int    `json:"limit"`
	AcceptedDebt         int    `json:"accepted_debt"`
	AcceptedLimit        int    `json:"accepted_limit"`
	NearAcceptedCapacity bool   `json:"near_accepted_capacity"`
	AnnouncedFYIs        int    `json:"announced_fyis"`
	NearCapacity         bool   `json:"near_capacity"`
	Hint                 string `json:"hint,omitempty"`
}

// MailboxCapacity counts current admission debt and separately retained FYIs.
func (s *State) MailboxCapacity(agent string) MailboxCapacity {
	return s.finishMailboxCapacity(s.mailboxCounts(agent))
}

// mailboxCounts is historical ownership/read evidence, independent of today's
// admission thresholds. Fold decisions must not call the presentation wrapper.
func (s *State) mailboxCounts(agent string) MailboxCapacity {
	var c MailboxCapacity
	for _, m := range s.MailTo(agent) {
		if m.To == agent {
			s.countMailboxCapacity(&c, m)
		}
	}
	return c
}

// Board is a fleet view: aggregate once, rather than rescan all mail per row.
func (s *State) mailboxCapacityWarnings() map[string]MailboxCapacity {
	counts := make(map[string]MailboxCapacity)
	for _, m := range s.Messages {
		c := counts[m.To]
		s.countMailboxCapacity(&c, m)
		counts[m.To] = c
	}
	for id, c := range counts {
		c = s.finishMailboxCapacity(c)
		if c.NearCapacity || c.NearAcceptedCapacity {
			counts[id] = c
		} else {
			delete(counts, id)
		}
	}
	return counts
}

func (s *State) countMailboxCapacity(c *MailboxCapacity, m *Message) {
	if !s.capacityMail(m, m.To) {
		return
	}
	if m.acceptedQueueDebt() {
		c.AcceptedDebt++
	}
	if !m.Terminal() && m.FYIPresented() {
		c.AnnouncedFYIs++
	}
	if s.UnreadMailboxMail(m, m.To) {
		c.Depth++
	}
}

func (s *State) finishMailboxCapacity(c MailboxCapacity) MailboxCapacity {
	c.Limit = s.Limits.MaxMailboxDepth
	// ceil(80%): one fifth of the admission budget remains for new handoffs.
	c.NearCapacity = c.Limit > 0 && c.Depth >= c.Limit-c.Limit/5
	c.AcceptedLimit = s.Limits.AcceptedDebtLimit()
	c.NearAcceptedCapacity = c.AcceptedDebt >= c.AcceptedLimit-c.AcceptedLimit/5
	if c.NearCapacity {
		c.Hint = "call inbox() or check_in() to read outstanding mail"
	}
	if c.NearAcceptedCapacity {
		if c.Hint != "" {
			c.Hint += ". "
		}
		c.Hint += "call check_in() for owed_work and respond(done) on completed requests"
	}
	return c
}

// AcceptedDebtLimit supplies the default for configurations and snapshots
// from before the accepted-work limit existed.
func (l Limits) AcceptedDebtLimit() int {
	if l.MaxAcceptedDebt > 0 {
		return l.MaxAcceptedDebt
	}
	return defaultAcceptedDebtLimit
}

// UnreadMailboxMail uses recipient-specific delivery and ack evidence. Mail
// transferred from another mailbox does not inherit that recipient's read.
func (s *State) UnreadMailboxMail(m *Message, agent string) bool {
	if m == nil {
		return false
	}
	return unreadMailboxMessage(m, s.capacityMail(m, agent))
}

func unreadMailboxMessage(m *Message, readable bool) bool {
	if m.Terminal() || !readable {
		return false
	}
	if m.Type == MsgNotify {
		return !m.FYIPresented()
	}
	at := max(m.AdoptedAt, 1)
	return m.DeliveredAt < at && m.AckedAt < at
}

// Legacy recorded capacity sends retain their former displacement rule. This
// count deliberately includes accepted debt and already-presented asks.
func (s *State) legacyMailboxDepth(agent string) int {
	n := 0
	for _, m := range s.MailTo(agent) {
		if m.To == agent && mailboxDepthMessage(m, s.capacityMail(m, agent), false) {
			n++
		}
	}
	return n
}

func mailboxDepthMessage(m *Message, readable, unreadOnly bool) bool {
	if unreadOnly {
		return unreadMailboxMessage(m, readable)
	}
	// Historical accepted debt counts even below the reader watermark.
	return m.acceptedQueueDebt() || (readable && !m.Terminal() && !m.FYIPresented())
}

func (s *State) capacityMail(m *Message, agent string) bool {
	return s.capacityMailAtFloor(m, agent, s.mailFloor(agent))
}

func (s *State) capacityMailAtFloor(m *Message, agent string, floor uint64) bool {
	return m.To == agent && (m.Serial >= floor || s.adoptedFor(m, agent))
}

// FYIPresented reports a recorded announcement or recipient delivery. An
// adopted FYI cannot inherit the previous recipient's delivery receipt.
func (m *Message) FYIPresented() bool {
	return m.Type == MsgNotify && (m.Consumed || m.NotifyAnnouncedAt >= max(m.AdoptedAt, 1) ||
		(m.State == MsgStateDelivered && m.DeliveredAt >= m.AdoptedAt))
}

func (s *State) capacityDisplacement(op *Op) (*Message, bool) {
	return s.capacityDisplacementWithLimit(op, s.Limits.MaxMailboxDepth)
}

func (s *State) capacityDisplacementWithLimit(op *Op, limit int) (*Message, bool) {
	// Admission and historical replay need counts and minima, not the sorted
	// global mail index. Rebuilding it after every send dominated replay (#998).
	floor := s.mailFloor(op.To)
	var oldest, oldestUnread *Message
	depth, fyis := 0, 0
	for _, m := range s.capacityCandidates(op.To) {
		if m.To != op.To {
			continue
		}
		readable := s.capacityMailAtFloor(m, op.To, floor)
		if mailboxDepthMessage(m, readable, op.MailboxUnreadOnly) {
			depth++
		}
		if !pendingCapacityFYI(m, readable) {
			continue
		}
		fyis++
		oldest = olderCapacityMail(oldest, m)
		if !m.FYIPresented() {
			oldestUnread = olderCapacityMail(oldestUnread, m)
		}
	}
	if op.MailboxUnreadOnly {
		depth -= s.supersededUnreadDepth(op, floor)
	}
	if depth >= limit {
		// Giving up an already-presented FYI frees no unread capacity.
		return oldestUnread, oldestUnread == nil
	}
	// Exempt FYIs have a separate retention bound. New FYIs may replace their
	// oldest sibling without consuming an ask's admission budget.
	if op.MsgType == MsgNotify && fyis >= limit {
		return oldest, false
	}
	return nil, false
}

func pendingCapacityFYI(m *Message, readable bool) bool {
	return readable && m.Type == MsgNotify && (m.State == MsgStatePending || m.State == MsgStateDelivered)
}

func olderCapacityMail(oldest, candidate *Message) *Message {
	if oldest == nil || candidate.Serial < oldest.Serial {
		return candidate
	}
	return oldest
}

func (s *State) supersededUnreadDepth(op *Op, floor uint64) int {
	depth := 0
	for _, serial := range op.Supersedes {
		if m := s.Messages[serial]; m != nil && unreadMailboxMessage(m, s.capacityMailAtFloor(m, op.To, floor)) {
			depth++ // Preserve each recorded occurrence, including duplicates.
		}
	}
	return depth
}

func (s *State) validMailboxContactSource(op *Op, m *Message) bool {
	if m == nil || m.Type == MsgNotify {
		return false
	}
	if op.MailboxUnreadOnly {
		return s.UnreadMailboxMail(m, m.To) && s.MailboxCapacity(m.To).Depth >= s.Limits.MaxMailboxDepth
	}
	return (!m.Terminal() || m.DurableDebt()) && s.capacityMail(m, m.To) &&
		s.legacyMailboxDepth(m.To) >= s.Limits.MaxMailboxDepth
}

func (s *State) admitMailboxBudget(op *Op) error {
	if !op.MailboxUnreadOnly || op.MailboxCapacity {
		return s.admitMailboxCapacity(op)
	}
	switch op.Kind {
	case OpContactEscalate:
		if op.ContactMailboxFull {
			return nil // checked with the source ask in admitContact
		}
	case OpRespond:
		if op.QueueDebt && (op.Disposition == "queue" || op.Disposition == "approve") {
			return s.admitAcceptedDebt(op)
		}
	}
	return errf("E_BAD_ARG", "record the unread budget on a capacity send or acceptance",
		"invalid mailbox policy carrier")
}

func (s *State) admitMailboxCapacity(op *Op) error {
	if !op.MailboxCapacity {
		return nil
	}
	if op.Kind != OpSendMessage && op.Kind != OpStalledWorkNotified && op.Kind != OpClaudeRelayNotified &&
		op.Kind != OpProjectNotified && op.Kind != OpProjectLeaveRequest && !finishedWakeNotice(op.Kind) {
		return errf("E_BAD_ARG", "mailbox capacity is recorded on sends only", "invalid capacity carrier")
	}
	if s.AgentByToken(op.Token) == nil {
		return ErrBadToken
	}
	if op.OpID != "" {
		if l := s.AgentByToken(op.Token); l != nil {
			if _, ok := s.Dedup[dedupKey(l.ID, op.OpID)]; ok {
				return nil
			}
		}
	}
	if !s.Answerable(op.To) {
		return nil
	} // preserve the ordinary unknown-recipient error
	if _, refused := s.capacityDisplacement(op); refused {
		return ErrMailboxFull
	}
	return nil
}

func (s *State) admitAcceptedDebt(op *Op) error {
	m, actor := s.Messages[op.MsgSerial], s.AgentByToken(op.Token)
	// Preserve ordinary errors for a missing, unauthorised or already-terminal
	// ask. Starting an existing queued request does not consume another slot.
	if m == nil || actor == nil || m.To != actor.ID || m.Terminal() ||
		s.AcceptedDebtCount(actor.ID) < s.Limits.AcceptedDebtLimit() {
		return nil
	}
	return errf("E_ACCEPTED_DEBT_FULL", "call check_in() for owed_work and respond(done) on completed requests",
		"accepted work reached its limit")
}

func (s *State) admitBulkFYI(op *Op) error {
	if op.NotifyThroughSerial == 0 {
		return nil
	}
	if op.Kind != OpAckMessage || op.MsgSerial != 0 || op.NotifyThroughSerial > s.Serial ||
		op.NotifyConsumption != "" || op.NotifyAnnounced != nil {
		return errf("E_BAD_ARG", "call ack with either msg_serial or notify_through_serial from check_in, never both",
			"invalid FYI prefix")
	}
	if s.AgentByToken(op.Token) == nil {
		return ErrBadToken
	}
	return nil
}

func (s *State) applyBulkFYI(l *Agent, op *Op, now time.Time) (Result, []Event, error) {
	var evs []Event
	count := 0
	// Stable event order is part of the replay contract, including sender notices.
	for _, id := range sortedMessageKeys(s.Messages) {
		m := s.Messages[id]
		if id > op.NotifyThroughSerial || m.Type != MsgNotify || !s.ownMailboxMessage(m, l) ||
			!s.capacityMail(m, l.ID) || !m.FYIPresented() || m.Consumed {
			continue
		}
		m.Consumed = true
		m.NotifyConsumption = "bulk"
		if !m.Terminal() {
			m.State = MsgStateAcked
			m.AckedAt = s.Serial + 1
			m.TerminalAt = now
		}
		count++
		evs = append(evs, Event{
			Type: "message.consumed", Agent: l.ID, To: m.From,
			Data: map[string]any{"msg_serial": m.Serial},
		})
	}
	return Result{"ok": true, "consumed_count": count, "notify_through_serial": op.NotifyThroughSerial}, evs, nil
}

// oldestDisplaceableNotify picks the notify a full mailbox gives up for a new
// one. ONLY FROM THE MAIL THAT COUNTS: capacity excludes a previous occupant's
// mail below the watermark, and this picked from all of it, so a notify to a
// full mailbox displaced an invisible predecessor notify, freed no counted
// slot, and landed anyway. With capacity two the replacement held three, and
// every further predecessor notify allowed one more. Found by the pre-release
// review, round twenty-six.
func (s *State) oldestDisplaceableNotify(agent string) *Message {
	var oldest *Message
	floor := s.mailFloor(agent)
	for _, m := range s.MailTo(agent) {
		if m.To == agent && m.Type == MsgNotify &&
			(m.Serial >= floor || s.adoptedFor(m, agent)) &&
			(m.State == MsgStatePending || m.State == MsgStateDelivered) {
			if oldest == nil || m.Serial < oldest.Serial {
				oldest = m
			}
		}
	}
	return oldest
}
