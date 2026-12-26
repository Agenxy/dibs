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
	return core.AdmitHumanAuthority(e.humanAuthorityPolicy,
		core.HumanAuthorityPrincipal{Kind: core.HumanAuthorityLegacy},
		core.HumanAuthorityRequest{Action: action}, core.HumanAuthorityFacts{})
}
