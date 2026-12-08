// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "time"

// MaxSupersededAsks bounds the work in one atomic send.
const MaxSupersededAsks = 64

func checkSupersedes(op *Op) error {
	if len(op.Supersedes) == 0 {
		return nil
	}
	if op.Kind != OpSendMessage || len(op.Supersedes) > MaxSupersededAsks {
		return errf("E_BAD_ARG", "use supersedes on send with at most 64 distinct earlier ask serials",
			"invalid supersedes carrier or size")
	}
	seen := make(map[uint64]bool, len(op.Supersedes))
	for _, serial := range op.Supersedes {
		if serial == 0 || seen[serial] {
			return errf("E_BAD_ARG", "list each positive superseded serial once", "zero or duplicate superseded serial")
		}
		seen[serial] = true
	}
	return nil
}

func (s *State) admitSupersedes(op *Op) error {
	if len(op.Supersedes) == 0 {
		return nil
	}
	actor := s.AgentByToken(op.Token)
	if actor == nil {
		return ErrBadToken
	}
	if s.HasIdentifiedSend(actor.ID, op.OpID) {
		return nil // the digest owns retries, including ones whose asks are now withdrawn
	}
	for _, serial := range op.Supersedes {
		m := s.Messages[serial]
		if !senderOwnsMessage(m, actor) || !s.capacityMail(m, op.To) {
			return errf("E_NOT_SENDER", "use read_mail to select your earlier asks to this same recipient",
				"superseded ask is outside this send's conversation")
		}
		if err := supersessionEligibility(m, op.Merge); err != nil {
			return err
		}
	}
	return nil
}

func supersessionEligibility(m *Message, replacement *MergeRequest) error {
	matchingMerge := m.Merge != nil && replacement != nil &&
		m.Merge.From == replacement.From && m.Merge.Into == replacement.Into
	if m.Type != MsgRequest && m.Type != MsgQuestion || m.Grant != "" || m.Adopt != "" ||
		m.Recovery != nil || m.Merge != nil && !matchingMerge {
		return errf("E_BAD_DISPOSITION",
			"supersede an ordinary unfinished ask, or send a fresh merge request for the same source and survivor",
			"superseded message is neither an ordinary ask nor a matching merge request")
	}
	return withdrawalEligibility(m)
}

func (s *State) supersedeAsks(l *Agent, op *Op, replacement uint64, now time.Time) []Event {
	var evs []Event
	reorder := false
	withdrawal := &Op{SupersededBy: replacement, RetainUntil: op.RetainUntil}
	for _, serial := range op.Supersedes {
		m := s.Messages[serial]
		reorder = reorder || m.State == MsgStateQueued
		evs = append(evs, s.withdrawRecord(l, m, withdrawal, now))
	}
	if reorder {
		queue := s.TaskQueue(op.To)
		s.setQueueOrder(queue, l.ID, now)
		evs = append(evs, s.queueEvents(queue, l.ID, "message.queue_changed", 0)...)
	}
	return evs
}

func addSupersededResult(result Result, op *Op) {
	if len(op.Supersedes) != 0 {
		result["superseded"] = op.Supersedes
	}
}
