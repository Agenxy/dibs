// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "strings"

// ReservedIdentityNonce reports namespaces assigned by the board itself.
func ReservedIdentityNonce(nonce string) bool {
	return strings.HasPrefix(nonce, "human:") || strings.HasPrefix(nonce, "system:")
}

// ReservedIdentityRow also covers retained archives and historical aliases.
func (s *State) ReservedIdentityRow(id string) bool {
	row := s.Agents[id]
	if row == nil {
		return false
	}
	if ReservedIdentityNonce(row.Nonce) || row == s.BoundHuman() {
		return true
	}
	for nonce, owner := range s.Nonces {
		if owner == id && ReservedIdentityNonce(nonce) {
			return true
		}
	}
	return false
}

func (s *State) admitReservedMailboxEffects(op *Op) error {
	switch op.Kind {
	case OpBindSession:
		if actor := s.AgentByToken(op.Token); actor != nil && s.ReservedIdentityRow(actor.ID) {
			return ErrHumanIdentity
		}
	case OpAdoptAgent:
		if s.ReservedIdentityRow(op.To) {
			return ErrHumanMailboxIsTheirs
		}
	case OpMergeAgents:
		return s.admitReservedMerge(op.To, op.MergeInto)
	case OpSendMessage:
		return s.admitReservedTransfers("", op.Merge, op.Recovery)
	case OpRespond:
		if m := s.Messages[op.MsgSerial]; op.Disposition == "approve" && m != nil {
			return s.admitReservedTransfers(m.Adopt, m.Merge, m.Recovery)
		}
	}
	return nil
}

func (s *State) admitReservedTransfers(adopt string, merge *MergeRequest, recovery *RecoveryRequest) error {
	if s.ReservedIdentityRow(adopt) {
		return ErrHumanMailboxIsTheirs
	}
	if merge != nil {
		if err := s.admitReservedMerge(merge.From, merge.Into); err != nil {
			return err
		}
	}
	if recovery != nil {
		return s.admitReservedMerge(recovery.From, recovery.Into)
	}
	return nil
}

func (s *State) admitReservedMerge(from, into string) error {
	if s.ReservedIdentityRow(from) || s.ReservedIdentityRow(into) {
		return errf("E_NOT_PERMITTED", "choose two ordinary agent rows for the merge",
			"operator and daemon mailboxes are reserved")
	}
	return nil
}

func admitReservedIdentityNonces(op *Op) error {
	if op.Kind != OpRegister && op.Kind != OpResume {
		return nil
	}
	if op.HumanMint && op.Kind == OpRegister && len(op.RecoveryNonces) == 0 &&
		(strings.HasPrefix(op.Nonce, "human:") || op.Nonce == DibsNonce) {
		return nil
	}
	if ReservedIdentityNonce(op.Nonce) || ReservedIdentityNonce(op.MintedNonce) {
		return ErrHumanIdentity
	}
	for _, nonce := range op.RecoveryNonces {
		if ReservedIdentityNonce(nonce) {
			return ErrHumanIdentity
		}
	}
	return nil
}
