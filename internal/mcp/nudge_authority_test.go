// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"context"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

func TestNudgeAuthorityAndRouteHintsThroughMCP(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DIBS_DIR", t.TempDir())
	srv, eng, _ := newServerWithEngine(t)
	member := toolCall(t, srv, "register", map[string]any{"name": "nudge-member"})
	lead := toolCall(t, srv, "register", map[string]any{"name": "nudge-coordinator"})
	admin := toolCall(t, srv, "register", map[string]any{"name": "nudge-admin"})
	for name, role := range map[string]string{"nudge-coordinator": core.RoleCoordinator, "nudge-admin": core.RoleAdmin} {
		if _, err := eng.GrantRole(context.Background(), name, role); err != nil {
			t.Fatal("setup: grant role:", err)
		}
	}
	_, human, err := eng.HumanAgent(context.Background())
	if err != nil || human == "" {
		t.Fatal("setup: mint authenticated human:", err)
	}
	ag := toolCall(t, srv, "register", map[string]any{
		"name": "nudge-ag", "harness": "Antigravity", "surface": "antigravity-app",
	})
	if member["token"] == nil || lead["token"] == nil || admin["token"] == nil || ag["agent_id"] == nil {
		t.Fatal("setup: registrations failed")
	}
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		t.Run(version, func(t *testing.T) {
			for _, tc := range []struct {
				name, agent, code, hint string
				token                   any
			}{
				{"unrelated", "nudge-ag", "E_NUDGE_FORBIDDEN", "send wakeable mail", member["token"]},
				{"coordinator", "nudge-member", "E_BAD_NUDGE", "diagnose_wake", lead["token"]},
				{"admin", "nudge-member", "E_BAD_NUDGE", "diagnose_wake", admin["token"]},
				{"person", "nudge-member", "E_BAD_NUDGE", "diagnose_wake", human},
				{"antigravity", "nudge-ag", "E_BAD_NUDGE", "retry_antigravity_quota", lead["token"]},
			} {
				t.Run(tc.name, func(t *testing.T) {
					got := toolCallOn(t, srv, version, "nudge", map[string]any{"token": tc.token, "agent": tc.agent})
					hint, _ := got["hint"].(string)
					if got["code"] != tc.code || !strings.Contains(hint, tc.hint) {
						t.Fatalf("authority or corrective hint: %v, want %s/%s", got, tc.code, tc.hint)
					}
				})
			}
		})
	}
}
