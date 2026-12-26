// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

// These are the actual internal answer methods, not a direct core decision.
// Missing-message input is safe against the old code too: it cannot contact a
// person, but its relay/callback path still lazily mints the human before failing.
func TestHumanAuthorityProtectedInternalAnswersRefuseBeforeIdentity(t *testing.T) {
	for _, name := range []string{"relay", "native", "notification_callback"} {
		t.Run(name, func(t *testing.T) {
			e := humanAuthorityInternalFixture(t)
			before, err := e.query(t.Context(), func() core.Result {
				return core.Result{"serial": e.state.Serial, "agents": len(e.state.Agents)}
			})
			if err != nil || before["agents"] != 0 || e.HumanIdentity() != "" {
				t.Fatal("fixture is not an empty running board")
			}
			switch name {
			case "relay":
				err = e.AnswerAsHuman(t.Context(), 1, "approve", "fixture")
			case "native":
				err = e.AnswerNativeHuman(t.Context(), "authority-fixture", 1, "approve", "fixture", "")
			case "notification_callback":
				e.respondAsHuman(1, "approve", "fixture")
			}
			if name != "notification_callback" {
				var refused *core.Error
				if !errors.As(err, &refused) || refused.Code != "E_HUMAN_AUTHORITY" || refused.Hint == "" {
					t.Errorf("internal answer did not return the authority refusal: %v", err)
				}
			}
			after, err := e.query(t.Context(), func() core.Result {
				return core.Result{"serial": e.state.Serial, "agents": len(e.state.Agents)}
			})
			if err != nil || after["serial"] != before["serial"] || after["agents"] != 0 || e.HumanIdentity() != "" {
				t.Fatal("refused answer mutated the board or lazily minted the human")
			}
		})
	}
}

// In-package tests cannot import humanauthoritytest, which imports engine.
// Use the same guarded constructor with the existing in-memory ledger/prober.
func humanAuthorityInternalFixture(t *testing.T) *Engine {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DIBS_DIR", filepath.Join(home, "fixture-profile"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("DIBS_NOTIFY", "")
	e := NewWithHumanAuthorityForTest(core.NewState("authority-fixture", core.DefaultLimits()),
		&memLedger{}, deadProber{}, core.HumanAuthorityPolicy{Protected: true, BoardID: "fixture-board", Generation: 1})
	ctx, cancel := context.WithCancel(t.Context())
	go e.Run(ctx)
	t.Cleanup(func() {
		cancel()
		<-e.Done()
	})
	return e
}
