// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

// Limits constrain new requests, never an operation already accepted into the
// ledger. Keep shape and state checks here so changing configuration cannot
// make the daemon refuse its own history. Future blob puts record their decision.
type resourceBound struct {
	size, limit int
	field       string
}

func admitResourceShape(op *Op, lim Limits) error {
	var bounds []resourceBound
	switch op.Kind {
	case OpRegister:
		bounds = []resourceBound{
			{len(op.Name), lim.MaxNameBytes, "name"},
			{len(op.Description), lim.MaxDescBytes, "description"},
			{len(op.Nonce), lim.MaxIDBytes, "nonce"},
		}
	case OpSetSlot:
		bounds = []resourceBound{
			{len(op.Text), lim.MaxBodyBytes, "slot text"},
			{len(op.Dirs), lim.MaxDirs, "dirs"},
			{len(op.Refs), lim.MaxDirs, "refs"},
		}
	case OpSendMessage, OpServiceNotify:
		bounds = []resourceBound{
			{len(op.Body), lim.MaxBodyBytes, "body"},
			{len(op.OpID), lim.MaxIDBytes, "op_id"},
		}
	case OpRespond:
		bounds = []resourceBound{{len(op.Body), lim.MaxBodyBytes, "response body"}}
	case OpClaim:
		bounds = []resourceBound{
			{len(op.Path), lim.MaxPathBytes, "path"},
			{len(op.Note), lim.MaxNoteBytes, "note"},
		}
	case OpSpaceOpen:
		bounds = []resourceBound{{len(op.Text), lim.MaxBodyBytes, "topic"}}
	case OpSpacePost, OpSpaceAnnounce:
		bounds = []resourceBound{{len(op.Body), lim.MaxBodyBytes, "space body"}}
	case OpVouchChild:
		bounds = []resourceBound{{len(op.Nonce), lim.MaxIDBytes, "nonce"}}
	}
	for _, b := range bounds {
		if b.size > b.limit {
			return errTooLarge(b.field, b.limit)
		}
	}
	if SendsMessage(op.Kind) {
		return admitAttachmentBounds(op.Attachments, lim)
	}
	return nil
}

func admitAttachmentBounds(atts []Attachment, lim Limits) error {
	if len(atts) > lim.MaxAttachments {
		return errTooLarge("attachments", lim.MaxAttachments)
	}
	for _, a := range atts {
		if a.IsBlob() { // canonical blob metadata is resolved by the fold
			continue
		}
		if len(a.Path) > lim.MaxPathBytes {
			return errTooLarge("fileref path", lim.MaxPathBytes)
		}
		if len(a.Hash) > lim.MaxFilerefHash {
			return errTooLarge("fileref hash", lim.MaxFilerefHash)
		}
	}
	return nil
}

func (s *State) admitResourceLimits(op *Op, capacityPending bool) error {
	l := s.AgentByToken(op.Token)
	if l == nil || l.Gone() {
		return nil // preserve the fold's authentication diagnosis
	}
	if err := s.admitNoticeLimits(l, op, capacityPending); err != nil {
		return err
	}
	if l.AckedSerial == 0 && (op.Kind == OpSetSlot || op.Kind == OpSpaceOpen || op.Kind == OpClaim) {
		return nil // these operations, unlike sending/responding, require check_in
	}
	switch op.Kind {
	case OpSetSlot:
		return s.admitSlotLimit(l, op)
	case OpSpaceOpen:
		return s.admitSpaceLimit(op)
	case OpClaim:
		return s.admitClaimLimit(l, op)
	case OpRespond:
		if !capacityPending && op.Disposition == "queue" {
			return s.admitLegacyQueueLimit(l, op)
		}
	}
	return nil
}

func (s *State) admitSlotLimit(l *Agent, op *Op) error {
	if _, exists := l.Slots[op.SlotID]; !exists && len(l.Slots) >= s.Limits.MaxSlotsPerAgent {
		return errf("E_SLOT_LIMIT", "undeclare an old slot first", "agent has %d slots (max)", len(l.Slots))
	}
	return nil
}

func (s *State) admitSpaceLimit(op *Op) error {
	id := cleanID(op.Space)
	if id != "" && s.Spaces[id] == nil && len(s.Spaces) >= s.Limits.MaxAgents {
		return spaceLimitError(len(s.Spaces))
	}
	return nil
}

func (s *State) admitNoticeLimits(l *Agent, op *Op, capacityPending bool) error {
	if !SendsMessage(op.Kind) {
		return nil
	}
	if len(op.Body) > s.Limits.MaxBodyBytes || len(op.OpID) > s.Limits.MaxIDBytes {
		return errTooLarge("body/op_id", s.Limits.MaxBodyBytes)
	}
	if capacityPending && op.Kind == OpSendMessage {
		return nil
	}
	send := *op
	if send.MsgType == "" {
		send.MsgType = MsgNotify // daemon notice wrappers send factual FYIs
	}
	return s.admitLegacyMailboxLimit(l, &send)
}

func (s *State) admitLegacyRegisterLimit(op *Op) error {
	total, persistent := s.RegistrationCapacity(op)
	if total || persistent {
		return s.registrationLimitError(total)
	}
	return nil
}

func spaceLimitError(count int) error {
	return errf("E_AGENT_LIMIT",
		"an agent Dibs opened from a declaration is reclaimed once its last member "+
			"leaves, so leave_space the ones you are done with. An agent somebody "+
			"opened by name outlives its members on purpose: standing agents are "+
			"the point, so leaving one frees nothing: merge_spaces it into the agent "+
			"that is the same work", "%d agents (max)", count)
}

func (s *State) admitLegacyMailboxLimit(l *Agent, op *Op) error {
	if op.MailboxCapacity || !s.Answerable(op.To) {
		return nil // modern mailbox admission records its own decision
	}
	if op.OpID != "" {
		if _, exists := s.Dedup[dedupKey(l.ID, op.OpID)]; exists {
			return nil // retries and payload conflicts are diagnosed by the fold
		}
	}
	depth := nonTerminalCount(s, op.To)
	if op.QueueDebt {
		depth += s.AcceptedDebtCount(op.To)
	}
	if depth >= s.Limits.MaxMailboxDepth && (op.MsgType != MsgNotify || s.oldestDisplaceableNotify(op.To) == nil) {
		return ErrMailboxFull
	}
	return nil
}

func (s *State) admitLegacyQueueLimit(l *Agent, op *Op) error {
	m := s.Messages[op.MsgSerial]
	if op.MailboxUnreadOnly || m == nil || m.To != l.ID || m.State == MsgStateQueued || m.Terminal() {
		return nil // retries do not acquire another debt slot; fold diagnoses the rest
	}
	if s.AcceptedDebtCount(l.ID) >= s.Limits.MaxMailboxDepth {
		return errf("E_MAILBOX_FULL", "complete or decline owed work before accepting more", "accepted work capacity reached")
	}
	return nil
}

func (s *State) admitClaimLimit(l *Agent, op *Op) error {
	if op.Mode != ClaimShared && op.Mode != ClaimExclusive {
		return nil // preserve the fold's bad-mode diagnosis
	}
	path := CleanPath(op.Path)
	// A conflict is an advisory result, not a new claim; renewals remain valid
	// even after the operator lowers capacity below existing occupancy.
	for _, c := range s.overlapping(l, path, repoPathOf(l, path), l.ID) {
		if op.Mode == ClaimExclusive || c.Mode == ClaimExclusive {
			return nil
		}
	}
	mine := 0
	for _, c := range s.Claims {
		if c.Agent != l.ID {
			continue
		}
		if c.Path == path {
			return nil
		}
		mine++
	}
	if mine >= s.Limits.MaxClaimsPerAgent || len(s.Claims) >= s.Limits.MaxClaimsGlobal {
		return errf("E_CLAIM_LIMIT", "release claims you no longer need", "claim limit reached (%d/agent, %d "+
			"global)", s.Limits.MaxClaimsPerAgent, s.Limits.MaxClaimsGlobal)
	}
	return nil
}
