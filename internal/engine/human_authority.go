// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import "github.com/agenxy/dibs/internal/core"

// NewWithHumanAuthorityForTest constructs a fixture, never a product engine.
// New keeps its existing signature and always leaves protection off. A source
// guard forbids product references to this constructor and the shared fixtures;
// a linked-binary guard checks that neither ships in dibd or dibs.
//
// Do not inline: a linked reference must remain visible to that binary guard.
//
//go:noinline
func NewWithHumanAuthorityForTest(
	st *core.State, led Ledger, prober Prober, policy core.HumanAuthorityPolicy, history ...[]core.Event,
) *Engine {
	e := New(st, led, prober, history...)
	e.humanAuthorityPolicy = policy
	return e
}

// AdmitLegacyHumanAuthority checks an existing human-acting ingress before it
// reads credentials, issues sessions, or lazily creates the human identity.
// Existing sign-ins are legacy evidence, never independent helper/seat proof.
// This check does no I/O and never enters the writer. OFF preserves all existing
// downstream permission checks. There is no product activation route in Part B.
func (e *Engine) AdmitLegacyHumanAuthority(action core.HumanAuthorityAction) error {
	err := core.AdmitHumanAuthority(e.humanAuthorityPolicy,
		core.HumanAuthorityPrincipal{Kind: core.HumanAuthorityLegacy},
		core.HumanAuthorityRequest{Action: action}, core.HumanAuthorityFacts{})
	if e.humanAuthorityObserver != nil {
		e.humanAuthorityObserver(action)
	}
	return err
}

// The reserved nonce index identifies ownership even when the run's human
// credential cache is empty. Neither names, roles, nor a caller's flags prove
// independent authority. This is writer-side resolution over the binding or the
// legacy account key captured before Run. Normal New leaves admission disabled.
func (e *Engine) admitHumanAuthorityActorLocked(actor *core.Agent, action core.HumanAuthorityAction) error {
	if actor == nil || !e.humanAuthorityPolicy.Protected || actor.ID != e.humanRowLocked() {
		return nil
	}
	return e.AdmitLegacyHumanAuthority(action)
}

// Normalize legacy human operations before address resolution, lazy identity
// creation or any other writer preparation. This does NOT introduce a trusted
// principal into Op, and replay never calls it. Unknown bearer operations stay
// unclassified, not silently ordinary human writes for some future seat.
func (e *Engine) admitHumanAuthorityOpLocked(op *core.Op) error {
	if op.HostAdmin {
		return e.AdmitLegacyHumanAuthority(core.HumanAuthorityHostCredential)
	}
	if op.ServiceAdmin || op.RoleByHuman {
		return e.AdmitLegacyHumanAuthority(core.HumanAuthorityAdministration)
	}
	switch op.Kind {
	case core.OpGrantRole, core.OpGrantPermission, core.OpRevokePermission, core.OpRelocateByHuman:
		if op.Token == "" {
			return e.AdmitLegacyHumanAuthority(core.HumanAuthorityAdministration)
		}
	}
	if !e.humanAuthorityPolicy.Protected {
		return nil // New is OFF: do not add even a state lookup to existing ingress.
	}
	action := core.HumanAuthorityUnclassified
	switch op.Kind {
	case core.OpRespond:
		action = core.HumanAuthorityAnswer
	case core.OpSendMessage, core.OpUpdate:
		action = core.HumanAuthorityHumanWrite
	case core.OpHostCredentialAdd, core.OpHostCredentialRevoke:
		action = core.HumanAuthorityHostCredential
	case core.OpGrantRole, core.OpGrantPermission, core.OpRevokePermission,
		core.OpRelocate, core.OpRelocateByHuman, core.OpServiceAdd, core.OpServiceRevoke:
		action = core.HumanAuthorityAdministration
	}
	return e.admitHumanAuthorityActorLocked(e.state.AgentByToken(op.Token), action)
}
