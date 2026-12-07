// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

func TestRealBridgeDistinguishesAmbientPlaceholderFromNonceRecovery(t *testing.T) {
	for _, tool := range []string{"check_in", "update", "register", "resume", "bind_session"} {
		t.Run(tool, func(t *testing.T) {
			f := newRecoveryStdio(t)
			const nonce = "fixture-desktop-nonce"
			registered, err := f.eng.Do(t.Context(), &core.Op{
				Kind: core.OpRegister, Name: "desktop-fixture", AgentKind: core.KindPersistent,
				Nonce: nonce, SessionID: recoveryFixtureThread,
				Agent: &core.AgentInfo{HostID: "recovery-host", Harness: "Claude Code", Surface: harnessenv.ClaudeDesktop},
			})
			if err != nil || registered["agent_id"] != "desktop-fixture" || registered["token"] == nil {
				t.Fatalf("setup: register desktop: %v / %v", registered, err)
			}
			observer, err := f.eng.Do(t.Context(), &core.Op{Kind: core.OpRegister, Name: "observer"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.eng.GrantRole(t.Context(), "observer", core.RoleCoordinator); err != nil {
				t.Fatal(err)
			}
			diagnose := func() core.Result {
				t.Helper()
				view, err := f.eng.DiagnoseWake(t.Context(), observer["token"].(string), "desktop-fixture")
				if err != nil || view["error"] != nil || view["session"] == nil {
					t.Fatalf("fixture diagnosis failed: %v / %v", view, err)
				}
				return view
			}
			if view := diagnose(); view["session"] != recoveryFixtureThread {
				t.Fatalf("setup: Desktop initially bound to %v", view["session"])
			}
			f.thread = "" // the real stdio subprocess supplies its process fallback
			token := registered["token"].(string)
			args := map[string]any{"token": token}
			switch tool {
			case "update":
				args["description"] = "new description from an ambient bridge"
			case "register":
				args = map[string]any{"name": "desktop-fixture", "nonce": nonce, "kind": "persistent"}
			case "resume":
				args = map[string]any{"nonce": nonce, "resume_id": "fixture-resume"}
			case "bind_session":
				args["session_id"] = "bridge-67330"
			}
			res := recoveryStdioOK(t, f.call(tool, args))
			meta, _ := f.session.Load().(string)
			if !strings.HasPrefix(meta, "host-") && !strings.HasPrefix(meta, "bridge-") {
				t.Fatalf("setup: the real bridge did not emit a process fallback: %q", meta)
			}
			want := recoveryFixtureThread
			if tool == "register" || tool == "resume" {
				want = meta
				if res["agent_id"] != registered["agent_id"] || res["token"] == nil || res["token"] == token {
					t.Fatalf("nonce recovery did not move the original seat: %v", res)
				}
			}
			if diagnosis := diagnose(); diagnosis["session"] != want {
				t.Errorf("%s left session %v, want %q", tool, diagnosis["session"], want)
			}
		})
	}
}
