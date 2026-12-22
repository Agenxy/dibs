// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "time"

// FoldInputs contains non-drop policy that affects persisted state. Reply-only
// presentation stays current; see sleepingNote's separately tested boundary.
// Nil retains the exact historical configuration-dependent fold.
type FoldInputs struct {
	Send           *SendFoldInputs `json:"send,omitempty"`
	LinkedDeadline *time.Duration  `json:"linked_deadline_ns,omitempty"`
	RegisterTTL    *time.Duration  `json:"register_ttl_ns,omitempty"`
}

// SendFoldInputs covers both immediate and first-awareness response clocks.
type SendFoldInputs struct {
	DefaultDeadline    time.Duration `json:"default_deadline_ns"`
	MaxDeadline        time.Duration `json:"max_deadline_ns"`
	PersistentDeadline time.Duration `json:"persistent_deadline_ns"`
}

// PlanFoldInputs is pure. The writer replaces caller-supplied metadata before
// size checking, fencing or Apply, including operations that construct sends.
func PlanFoldInputs(op *Op, limits Limits) *FoldInputs {
	var inputs FoldInputs
	if SendsMessage(op.Kind) {
		inputs.Send = &SendFoldInputs{limits.DefaultDeadline, limits.MaxDeadline, limits.MaxDeadlineDormant}
	}
	if op.Kind == OpLinkReceipt {
		inputs.LinkedDeadline = new(time.Duration)
		*inputs.LinkedDeadline = limits.MaxDeadlineDormant
	}
	if op.Kind == OpRegister {
		inputs.RegisterTTL = new(time.Duration)
		*inputs.RegisterTTL = limits.AgentTTL
	}
	if inputs.Send == nil && inputs.LinkedDeadline == nil && inputs.RegisterTTL == nil {
		return nil
	}
	return &inputs
}

// replay-limit-boundary: only nil historical send carriers read today's policy.
func (op *Op) sendFoldInputs(s *State) SendFoldInputs {
	if op.Fold != nil && op.Fold.Send != nil {
		return *op.Fold.Send
	}
	return SendFoldInputs{s.Limits.DefaultDeadline, s.Limits.MaxDeadline, s.Limits.MaxDeadlineDormant}
}

// replay-limit-boundary: only nil historical receipt carriers read today's policy.
func (op *Op) linkedDeadline(s *State) time.Duration {
	if op.Fold != nil && op.Fold.LinkedDeadline != nil {
		return *op.Fold.LinkedDeadline
	}
	return s.Limits.MaxDeadlineDormant
}

// replay-limit-boundary: only nil historical register carriers read today's policy.
func (op *Op) registerTTL(s *State) time.Duration {
	if op.Fold != nil && op.Fold.RegisterTTL != nil {
		return *op.Fold.RegisterTTL
	}
	return s.Limits.AgentTTL
}
