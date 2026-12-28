// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestHumanAuthorityHumanTouchPreservesObserverContract(t *testing.T) {
	for _, tc := range []struct {
		name      string
		protected bool
	}{{"protected", true}, {"off", false}} {
		t.Run(tc.name, func(t *testing.T) {
			e, person, _, log := boundAuthorityFixture(t, tc.protected)
			ctx := t.Context()
			id, bearer, err := e.HumanAgent(ctx)
			if err != nil || id != person || bearer == "" {
				t.Fatal("setup did not warm the legacy human identity:", err)
			}
			old := time.Now().Add(-time.Minute)
			before, err := e.query(ctx, func() core.Result {
				e.seen[person] = old
				return core.Result{"serial": e.state.Serial, "ops": len(log.ops)}
			})
			if err != nil {
				t.Fatal("setup liveness:", err)
			}
			e.HumanTouch(ctx)
			after, err := e.query(ctx, func() core.Result {
				return core.Result{"seen": e.seen[person], "serial": e.state.Serial, "ops": len(log.ops)}
			})
			if err != nil || after["serial"] != before["serial"] || after["ops"] != before["ops"] {
				t.Fatal("liveness refresh changed replayable state:", err)
			}
			seen, ok := after["seen"].(time.Time)
			if !ok || tc.protected && !seen.Equal(old) || !tc.protected && !seen.After(old) {
				t.Errorf("protected=%t: unexpected human liveness transition %v -> %v", tc.protected, old, seen)
			}
			if e.HumanIdentity() != person {
				t.Error("the observer can no longer resolve the human row")
			}
		})
	}
}
