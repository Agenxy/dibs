// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "time"

func (s *State) isLiveRegisterRetry(l *Agent, now time.Time) bool {
	return liveRegisterRetry(l, now, s.Limits.AgentTTL)
}

func liveRegisterRetry(l *Agent, now time.Time, ttl time.Duration) bool {
	return l != nil && l.Status == StatusActive && now.Sub(l.LastCoordination) <= ttl && l.CreatedSerial > 0
}

// AdmitRegisterVouch validates the voucher after ingress resolves the effective
// nonce and session. The recorded parent serial also enables the new fold.
func (s *State) AdmitRegisterVouch(op *Op, now time.Time) error {
	op.ReattachParentCreated = 0
	if op.Parent == "" || op.ParentNonce == "" {
		return nil
	}
	child := s.registerVouchTarget(op, now)
	if child == nil {
		return nil // new registrations retain their creation-time voucher rule
	}
	parent := s.Agents[op.Parent]
	if child.ParentProven && (parent == nil || child.Parent != parent.ID || !child.vouchedBy(parent)) {
		return errf("E_PARENT_ALREADY_PROVEN", "register again without parent and parent_nonce to retain your proven parent",
			"this agent already has a different proven parent")
	}
	if parent.Retired() || !parent.ChildNonces[op.ParentNonce] {
		return errf("E_BAD_PARENT_VOUCH",
			"use a fresh nonce from your parent's vouch_child, or register without parent and parent_nonce",
			"the parent voucher is not available")
	}
	if !child.ParentProven && s.vouchWouldCycle(parent, child.ID) {
		return errf("E_PARENT_CYCLE",
			"register without parent and parent_nonce, or use a voucher from outside your lineage",
			"the proposed parent would create a lineage cycle")
	}
	op.ReattachParentCreated = parent.CreatedSerial
	return nil
}

// registerVouchTarget uses the same recovery selection as applyRegister.
func (s *State) registerVouchTarget(op *Op, now time.Time) *Agent {
	id, known := s.Nonces[op.Nonce]
	if op.Nonce == "" || !known {
		return s.ReattachTarget(op)
	}
	child := s.Agents[id]
	if child != nil && (child.Name == op.Name || s.isLiveRegisterRetry(child, now)) {
		return child
	}
	return nil // applyRegister diagnoses an indexed nonce conflict
}

// vouchWouldCycle follows the recorded parent chain. Its bound also rejects
// a chain already caught in a cycle.
func (s *State) vouchWouldCycle(parent *Agent, child string) bool {
	for range len(s.Agents) {
		if parent == nil {
			return false
		}
		if parent.ID == child {
			return true
		}
		parent = s.Agents[s.provenParentID(parent)]
	}
	return parent != nil
}

// provenParentID preserves historical lineage walks and checks the issuer's
// incarnation for a voucher that was attached to an existing child.
func (s *State) provenParentID(child *Agent) string {
	if child == nil || !child.ParentProven {
		return ""
	}
	if child.VouchedParentCreated != 0 && !child.provenChildOf(s.Agents[child.Parent]) {
		return ""
	}
	return child.Parent
}

func (l *Agent) provenChildOf(parent *Agent) bool {
	return parent != nil && l.ParentProven && l.Parent == parent.ID &&
		(l.VouchedParentCreated == 0 || l.VouchedParentCreated == parent.CreatedSerial)
}

func (l *Agent) vouchedBy(parent *Agent) bool {
	if l.VouchedParentCreated != 0 {
		return l.VouchedParentCreated == parent.CreatedSerial
	}
	return parent.CreatedSerial < l.CreatedSerial
}

func (s *State) applyReattachVouch(child *Agent, op *Op) {
	if op.ReattachParentCreated == 0 {
		return
	}
	delete(s.Agents[op.Parent].ChildNonces, op.ParentNonce)
	child.Parent = op.Parent
	child.ParentProven = true
	child.VouchedParentCreated = op.ReattachParentCreated
}
