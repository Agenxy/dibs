// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine_test

import (
	"errors"
	"testing"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/humanauthoritytest"
)

func TestHumanAuthorityFixtureDoesNotEnableNormalConstructor(t *testing.T) {
	policy := core.HumanAuthorityPolicy{Protected: true, BoardID: "fixture-board", Generation: 1}
	protected := humanauthoritytest.NewEngine(core.NewState("fixture", core.DefaultLimits()), nil, nil, policy)
	// A later mutation of the caller's value cannot change the immutable copy.
	policy.Protected = false
	normal := engine.New(core.NewState("normal", core.DefaultLimits()), nil, nil)
	for action := core.HumanAuthorityUnclassified; action <= core.HumanAuthorityAdministration+1; action++ {
		if err := normal.AdmitLegacyHumanAuthority(action); err != nil {
			t.Fatalf("New enabled protection for action %d: %v", action, err)
		}
		var denied *core.Error
		if err := protected.AdmitLegacyHumanAuthority(action); !errors.As(err, &denied) ||
			denied.Code != "E_HUMAN_AUTHORITY" || denied.Hint == "" {
			t.Fatalf("fixture accepted legacy action %d or lost its corrective hint: %v", action, err)
		}
	}
}
