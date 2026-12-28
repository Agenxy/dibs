// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"errors"
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

func TestHumanAuthorityRelocationPrecedesPlanning(t *testing.T) {
	for _, tc := range []struct {
		name      string
		protected bool
		want      string
	}{
		{"protected", true, "E_HUMAN_AUTHORITY"},
		{"off", false, "E_NO_AGENT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, person, bearer, log := boundAuthorityFixture(t, tc.protected)
			ctx := t.Context()
			before, err := e.query(ctx, func() core.Result {
				actor := e.state.AgentByToken(bearer)
				return core.Result{
					"ready":  actor != nil && actor.ID == person && actor.MayRelocate(),
					"serial": e.state.Serial, "ops": len(log.ops),
				}
			})
			if err != nil || before["ready"] != true {
				t.Fatal("fixture needs a current, historically authorized human bearer:", err)
			}
			// The target is deliberately absent. The old planner discloses
			// its absence before the writer can reject the human authority.
			const target, environment = "missing-fixture-agent", "fixture-environment"
			_, adminErr := e.RelocateByHuman(ctx, target, environment)
			_, bearerErr := e.Relocate(ctx, bearer, target, environment)
			for _, call := range []struct {
				name string
				err  error
			}{{"admin", adminErr}, {"bearer", bearerErr}} {
				var refusal *core.Error
				if !errors.As(call.err, &refusal) || refusal.Code != tc.want || refusal.Hint == "" {
					t.Errorf("%s: want %s with a hint before relocation, got %v", call.name, tc.want, call.err)
				}
			}
			_, badToken := e.Relocate(ctx, "fixture-invalid-token", target, environment)
			if codeOf(badToken) != core.ErrBadToken.Code {
				t.Errorf("bad-token contract changed: %v", badToken)
			}
			after, err := e.query(ctx, func() core.Result {
				return core.Result{"serial": e.state.Serial, "ops": len(log.ops)}
			})
			if err != nil || after["serial"] != before["serial"] || after["ops"] != before["ops"] {
				t.Fatal("refused relocation changed replayable state:", err)
			}
		})
	}
}
