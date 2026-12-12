// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"strings"
	"time"
)

func linkOutcomeDisposition(disposition string) bool {
	switch disposition {
	case "answer", "approve", "deny", "decline", "queue", "done":
		return true
	}
	return false
}

func (s *State) admitLinkReply(op *Op) error {
	m, actor := s.Messages[op.MsgSerial], s.AgentByToken(op.Token)
	if m == nil || m.LinkMail == nil || m.LinkMail.Outbound || actor == nil || m.To != actor.ID ||
		!linkOutcomeDisposition(op.Disposition) || !s.BoardLinks[m.LinkMail.Generation].Ready {
		return nil
	}
	return s.admitLinkQueueSpace(m.LinkMail.Generation)
}

func (s *State) queueLinkReply(actor *Agent, op *Op, result Result, events []Event) []Event {
	m := s.Messages[op.MsgSerial]
	if m == nil || m.LinkMail == nil || m.LinkMail.Outbound || !linkOutcomeDisposition(op.Disposition) {
		return events
	}
	id := m.LinkMail.Generation
	if !s.BoardLinks[id].Ready {
		result["link_outcome"] = "revoked"
		return events
	}
	remote, _, _ := strings.Cut(m.From, "@")
	s.enqueueLinkTransfer(id, LinkTransfer{
		Origin: s.Serial + 1, From: actor.ID, To: remote, Type: m.Type,
		Body: op.Body, ReplyTo: m.LinkMail.Origin, Outcome: m.State,
	})
	result["link_outcome"] = "queued"
	return append(events, Event{Type: "link.queued", Agent: actor.ID, Data: map[string]any{"link_id": id}})
}

func (s *State) admitLinkOutcome(op *Op) error {
	t := op.LinkTransfer
	m := s.Messages[t.ReplyTo]
	qualified := t.From + "@" + s.BoardLinks[op.LinkID].Alias
	if m == nil || m.LinkMail == nil || !m.LinkMail.Outbound || m.LinkMail.Generation != op.LinkID ||
		m.To != qualified || m.From != t.To || m.Type != t.Type ||
		!validLinkOutcome(t) || !validLinkedTransition(m, t.Outcome) {
		return errf("E_LINK_DESTINATION", "reply to a live linked ask from the original recipient mailbox",
			"no matching linked ask for this outcome")
	}
	return nil
}

func validLinkedTransition(m *Message, next string) bool {
	switch m.State {
	case MsgStateQueued:
		return next == MsgStateApproved || next == MsgStateDeclined
	case MsgStateApproved:
		return next == MsgStateDone
	case MsgStateExpiredSilent:
		return true // a retained ask can still receive the peer's decision
	default:
		return !m.Terminal()
	}
}

func validLinkOutcome(t *LinkTransfer) bool {
	switch t.Outcome {
	case MsgStateAnswered:
		return t.Type == MsgQuestion
	case MsgStateApproved, MsgStateQueued, MsgStateDenied, MsgStateDone:
		return t.Type == MsgRequest
	case MsgStateDeclined:
		return t.Type == MsgRequest || t.Type == MsgQuestion
	}
	return false
}

func (s *State) applyLinkOutcome(op *Op, now time.Time) []Event {
	t := op.LinkTransfer
	m := s.Messages[t.ReplyTo]
	m.State, m.Response, m.TerminalAt, m.RespondedAt = t.Outcome, t.Body, now, s.Serial+1
	m.OutcomeReadAt, m.ExpirySerial, m.ExpireDetail = 0, 0, ""
	return []Event{{
		Type: "message." + t.Outcome, Agent: m.To, To: m.From,
		Data: map[string]any{"msg_serial": m.Serial},
	}}
}
