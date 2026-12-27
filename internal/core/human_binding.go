// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"strings"
	"time"
)

// The binding op fences older ledger readers. Its snapshot feature keeps the
// same boundary after compaction.
const (
	OpBindBoardHuman      = "bind_board_human"
	FeatureBoardHumanBind = "board-human-binding/v1"
)

// HumanBinding names the particular incarnation selected by the operator on
// a stopped board. Nonce is daemon custody, retained separately because
// archival clears the row's own copy.
type HumanBinding struct {
	Row     string `json:"row"`
	Created uint64 `json:"created"`
	Nonce   string `json:"-"`
}

// BoundHuman resolves a binding without substituting a later incarnation.
func (s *State) BoundHuman() *Agent {
	if s.HumanBinding == nil {
		return nil
	}
	b := s.HumanBinding
	a := s.Agents[b.Row]
	if a == nil || a.CreatedSerial != b.Created || a.MergedInto != "" || s.Nonces[b.Nonce] != b.Row {
		return nil
	}
	return a
}

func (s *State) isHumanBindingCandidate(id string) bool {
	a := s.Agents[id]
	if a == nil || a.CreatedSerial == 0 || a.MergedInto != "" || a.Status == StatusClosed {
		return false
	}
	for nonce, owner := range s.Nonces {
		if owner == id && strings.HasPrefix(nonce, "human:") {
			return true
		}
	}
	return false
}

// PreviewHumanBinding reports counts only. The stopped-board command adds the
// ledger cut to its confirmation and rechecks both under the board lock.
func (s *State) PreviewHumanBinding(id string) (Result, error) {
	if s.HumanBinding != nil {
		return nil, errf("E_HUMAN_BINDING", "use the board's recorded operator mailbox",
			"the board already has an operator binding")
	}
	if !s.isHumanBindingCandidate(id) {
		return nil, errf("E_HUMAN_BINDING", "choose the exact retained operator row from the stopped board",
			"the selected row is not eligible for an operator binding")
	}
	a := s.Agents[id]
	counts, owed, outgoing := s.mergeMailCounts(id, 0)
	return Result{
		"row": a.ID, "created_serial": a.CreatedSerial, "name": a.Name, "status": a.Status,
		"messages": counts, "owed_requests": owed, "outgoing_envelopes": outgoing,
	}, nil
}

// OpenHumanBindingConflict counts both sides of open dialogue on the mailbox
// the destination account would otherwise use.
func (s *State) OpenHumanBindingConflict(selected, current string) int {
	if current == "" || current == selected {
		return 0
	}
	open := 0
	for _, m := range s.Messages {
		if m.Expecting() && (!m.Terminal() || m.DurableDebt()) &&
			(s.mergeOwnsMail(current, m) || m.From == current) {
			open++
		}
	}
	return open
}

func (s *State) admitHumanBinding(op *Op) error {
	if !op.HumanBindingOffline || op.HumanBinding == nil {
		return errf("E_HUMAN_BINDING", "use the stopped-board operator binding command",
			"operator binding requires the offline board lock")
	}
	b := op.HumanBinding
	if _, err := s.PreviewHumanBinding(b.Row); err != nil {
		return err
	}
	nonce := op.MintedNonce
	if s.Agents[b.Row].CreatedSerial != b.Created ||
		!strings.HasPrefix(nonce, "human:") || !validRotationCredential(strings.TrimPrefix(nonce, "human:")) ||
		s.Nonces[nonce] != "" || s.MergedNonceError(nonce) != nil ||
		!validRotationCredential(op.NewToken) || s.AgentByToken(op.NewToken) != nil {
		return errf("E_HUMAN_BINDING", "preview the current cut and confirm the operator row again",
			"operator binding inputs are stale or invalid")
	}
	return nil
}

func (s *State) applyHumanBinding(op *Op, now time.Time) (Result, []Event, error) {
	if op.HumanBinding == nil || s.Agents[op.HumanBinding.Row] == nil ||
		s.Agents[op.HumanBinding.Row].CreatedSerial != op.HumanBinding.Created {
		return nil, nil, errf("E_HUMAN_BINDING", "restore a verified board copy", "invalid operator binding record")
	}
	b := *op.HumanBinding
	b.Nonce = op.MintedNonce // the ledger seals the operation's credential field
	row := s.Agents[b.Row]
	if s.MergedNonces == nil {
		s.MergedNonces = map[string]MergedNonce{}
	}
	for nonce, id := range s.Nonces {
		if id == row.ID {
			delete(s.Nonces, nonce)
			s.MergedNonces[nonce] = MergedNonce{Rotated: true, From: row.ID, Serial: s.Serial + 1}
		}
	}
	for key, receipt := range s.Dedup {
		if receipt != nil && receipt.Agent == row.ID && receipt.Token != "" {
			delete(s.Dedup, key)
		}
	}
	row.Nonce, row.Token, row.NonceMinted = b.Nonce, op.NewToken, false
	s.HumanBinding = &b
	s.Nonces[b.Nonce] = b.Row
	s.recordSeatHold(op, row, "operator_binding")
	events := []Event{}
	s.finish(&events, now)
	return Result{"ok": true, "row": b.Row}, events, nil
}
