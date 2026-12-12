// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

func TestClientDriftMailsThePersonAndEachAdminOnce(t *testing.T) {
	e, ctx := runContactReplayEngine(t, core.NewState("client-drift", core.DefaultLimits()), &memLedger{}, nil)
	e.SetHumanNotifier(unavailablePriorityNotifier{})
	people, _, err := e.HumanAgent(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"operator-admin", "other-admin", "member"} {
		registerAgent(t, e, name)
		if name == "member" {
			continue
		}
		if _, err := e.GrantRole(ctx, name, core.RoleAdmin); err != nil {
			t.Fatal(err)
		}
	}
	const notice = "Codex marks Dibs hooks modified; review with dibs codex-hooks --trust."
	for range 2 {
		if err := e.ReportClientDrift(ctx, "codex-hook-approval", "episode-1", notice); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.query(ctx, func() core.Result {
		for id, want := range map[string]int{people: 1, "operator-admin": 1, "other-admin": 1, "member": 0} {
			var found int
			for _, msg := range e.state.Inbox(id) {
				if msg.Body == notice && msg.From == e.dibsRowLocked() {
					found++
				}
			}
			if found != want {
				t.Errorf("%s has %d client drift notices, want %d", id, found, want)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
