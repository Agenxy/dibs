// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// Package humanauthoritytest shares protected-policy fixtures, not runtime
// configuration. Non-test imports outside this package are forbidden by a guard.
package humanauthoritytest

import (
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
)

// NewEngine sets the fixture policy once, before Run. Production uses engine.New.
func NewEngine(
	st *core.State, led engine.Ledger, prober engine.Prober,
	policy core.HumanAuthorityPolicy, history ...[]core.Event,
) *engine.Engine {
	return engine.NewWithHumanAuthorityForTest(st, led, prober, policy, history...)
}
