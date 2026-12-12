// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "time"

const (
	// OpWithdrawMessage retracts a sender's unfinished ask or unread informational mail.
	OpWithdrawMessage = "withdraw_message"
	// MsgStateWithdrawn is a retracted message, never an answer or completed work.
	MsgStateWithdrawn = "withdrawn"
)

func checkWithdrawal(op *Op, lim Limits) error {
	withdraw := op.Kind == OpWithdrawMessage || (op.Kind == OpRespond && op.Disposition == "withdraw")
	if !withdraw {
		if op.SupersededBy != 0 {
			return errf("E_BAD_ARG", "superseded_by belongs to respond(withdraw)", "replacement on another operation")
		}
		return nil
	}
	if op.MsgSerial == 0 || op.SupersededBy == op.MsgSerial {
		return errf("E_BAD_ARG", "name a request, question, notify or handoff serial and a different replacement, if any",
			"invalid withdrawal serial")
	}
	if len(op.Body) > lim.MaxBodyBytes {
		return errTooLarge("withdrawal reason", lim.MaxBodyBytes)
	}
	if op.Milestone != 0 || len(op.Milestones) != 0 || op.Deliverable != "" {
		return errf("E_BAD_ARG", "withdraw takes body as reason and optional superseded_by, not work reports",
			"recipient fields on withdrawal")
	}
	return nil
}

// SenderOwnsRequest uses the same creation fence as read_mail, in both
// directions. Adoption grants recipient access, never sender authority.
func SenderOwnsRequest(m *Message, l *Agent) bool {
	return senderOwnsMessage(m, l) && m.Type == MsgRequest
}

func senderOwnsMessage(m *Message, l *Agent) bool {
	return m != nil && l != nil && m.From == l.ID &&
		(l.CreatedSerial == 0 || m.Serial >= l.CreatedSerial || MergedSenderOwns(m, l))
}

func senderOwnsWithdrawalReplacement(m, replacement *Message, l *Agent) bool {
	if !senderOwnsMessage(replacement, l) || replacement.Grant != "" ||
		replacement.Adopt != "" || replacement.ProjectLeave != "" || replacement.RetiresIdentity() {
		return false
	}
	return replacement.Type == MsgRequest || replacement.Type == MsgQuestion ||
		(m.Type == MsgHandoff && replacement.Type == MsgHandoff)
}

// Admission alone decides whether a NEW withdrawal is permitted. The fold
// keeps historical operations replayable as these rules evolve.
func (s *State) admitWithdrawal(op *Op) error {
	if op.Kind != OpWithdrawMessage && (op.Kind != OpRespond || op.Disposition != "withdraw") {
		return nil
	}
	l := s.AgentByToken(op.Token)
	if l == nil {
		return nil // normal authentication supplies the token error
	}
	m := s.Messages[op.MsgSerial]
	if !senderOwnsMessage(m, l) {
		return errf("E_NOT_SENDER",
			"withdraw a message YOU sent in this identity incarnation; read_mail shows its sender",
			"message is not owned by your current sender identity")
	}
	if m.LinkMail != nil && m.LinkMail.Outbound {
		return errf("E_LINK_ARGUMENT", "send a follow-up to the linked address if you need to retract an earlier ask",
			"linked mail cannot be withdrawn remotely")
	}
	if err := withdrawalEligibility(m); err != nil {
		return err
	}
	if op.SupersededBy != 0 {
		replacement := s.Messages[op.SupersededBy]
		if !senderOwnsWithdrawalReplacement(m, replacement, l) {
			hint := "superseded_by names another ordinary question or request YOU sent."
			if m.Type == MsgHandoff {
				hint += " Another handoff YOU sent also qualifies."
			}
			hint += " The recipient may differ. Use read_mail to check the replacement or omit superseded_by."
			return errf("E_NO_MESSAGE", hint, "replacement is unavailable or ineligible")
		}
	}
	return nil
}

func (s *State) applyWithdraw(l *Agent, op *Op, now time.Time) (Result, []Event) {
	m := s.Messages[op.MsgSerial]
	queued := m.State == MsgStateQueued
	evs := []Event{s.withdrawRecord(l, m, op, now)}
	if queued {
		queue := s.TaskQueue(m.To)
		s.setQueueOrder(queue, l.ID, now)
		evs = append(evs, s.queueEvents(queue, l.ID, "message.queue_changed", 0)...)
	}
	s.finish(&evs, now)
	return Result{
		"ok": true, "state": MsgStateWithdrawn, "msg_serial": m.Serial, "superseded_by": m.SupersededBy,
	}, evs
}

func (s *State) withdrawRecord(l *Agent, m *Message, op *Op, now time.Time) Event {
	if m.Type == MsgNotify || m.Type == MsgHandoff {
		s.removeUnreadContactSource(m)
	}
	m.State, m.WithdrawalReason, m.WithdrawnBy = MsgStateWithdrawn, op.Body, l.ID
	m.SupersededBy = op.SupersededBy
	m.QueueDebt, m.QueueOrderLocked, m.QueueRank, m.QueueLockBy = false, false, 0, ""
	m.Consumed = false // sender cannot acknowledge the recipient's receipt
	m.AckedAt = 0
	m.TerminalAt, m.RespondedAt = now, s.Serial+1
	m.OutcomeReadAt = s.Serial + 1 // sender has this call's receipt
	if op.RetainUntil != nil {
		m.RetainUntil = op.RetainUntil.UTC()
	}
	data := map[string]any{"msg_serial": m.Serial, "message_type": m.Type}
	if m.SupersededBy != 0 {
		data["superseded_by"] = m.SupersededBy
	}
	return Event{Type: "message.withdrawn", Agent: l.ID, To: m.To, Data: data}
}

func withdrawalEligibility(m *Message) error {
	if m.Type == MsgNotify {
		return notifyWithdrawalEligibility(m)
	}
	if m.Type == MsgHandoff {
		return handoffWithdrawalEligibility(m)
	}
	if m.Type != MsgRequest && m.Type != MsgQuestion {
		return errf("E_BAD_DISPOSITION",
			"withdraw only an unfinished request or unanswered question YOU sent; "+
				"an unread notify or handoff is also withdrawable",
			"cannot withdraw a %s", m.Type)
	}
	switch m.State {
	case MsgStatePending, MsgStateDelivered, MsgStateAcked:
		return nil
	case MsgStateQueued:
		if m.Type == MsgRequest {
			return nil
		}
	case MsgStateApproved:
		if m.Type == MsgRequest && m.Grant == "" && m.Adopt == "" && m.ProjectLeave == "" && !m.RetiresIdentity() {
			return nil
		}
		return errf("E_MSG_FINAL", "approval already performed this effect; withdrawal cannot undo it",
			"request already performed")
	}
	return errf("E_MSG_FINAL", "this message is finished; send a new request or question instead",
		"message already %s", m.State)
}

func handoffWithdrawalEligibility(m *Message) error {
	if m.State == MsgStatePending && !m.Consumed && m.DeliveredAt == 0 && m.AckedAt == 0 {
		return nil
	}
	return errf("E_MSG_FINAL", "this handoff was read, acknowledged or finished; send a follow-up to correct it",
		"handoff already %s", m.State)
}

// New notify/handoff withdrawals remove a source from the retained summary. Historical
// request/question withdrawals retain their original fold.
func (s *State) removeUnreadContactSource(m *Message) {
	c := s.Contacts[m.ContactEscalatedAt]
	if c == nil || !c.ResolvedAt.IsZero() {
		return
	}
	c.Count = max(0, c.Count-1)
	c.OldestSerial, c.HighWater = 0, 0
	for _, other := range s.Messages {
		if other.Serial == m.Serial || other.ContactEscalatedAt != c.Serial || other.State == MsgStateWithdrawn {
			continue
		}
		if c.OldestSerial == 0 || other.Serial < c.OldestSerial {
			c.OldestSerial = other.Serial
		}
		c.HighWater = max(c.HighWater, other.Serial)
	}
}

func notifyWithdrawalEligibility(m *Message) error {
	// A count-only announcement is not body presentation. Complete body
	// presentations and explicit acknowledgements consume FYIs.
	if m.Consumed {
		return errf("E_MSG_FINAL", "this notify was already presented; send a follow-up to correct it",
			"notify already presented")
	}
	if m.State == MsgStatePending || m.State == MsgStateDelivered {
		return nil
	}
	return errf("E_MSG_FINAL", "this notify is finished; send a new notify instead", "notify already %s", m.State)
}
