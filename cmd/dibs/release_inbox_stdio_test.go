// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/localtransport"
)

type replacementWatchProcess struct{}

func (replacementWatchProcess) Alive(int) bool                { return true }
func (replacementWatchProcess) StartMillis(int) (int64, bool) { return 5000, true }

func TestStdioReleasesOnlyTheReplacedInboxWatch(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("local Unix bridge transport")
	}
	limits := core.DefaultLimits()
	limits.IdleTTL = 500 * time.Millisecond
	f := newRecoveryStdioWithLimits(t, "", "", false, replacementWatchProcess{}, limits)
	f.wakeSocket = sockPath(t)
	listenLines(t, f.wakeSocket)
	writeCustodySessionWithSocket(t, f.dir, recoveryFixtureThread, f.wakeSocket)
	config := filepath.Join(f.dir, "dibs.toml")
	raw, err := os.ReadFile(config)
	if err != nil || !bytes.Contains(raw, []byte("sockets = false")) {
		t.Fatal("setup: cannot enable fixture sockets")
	}
	if err := os.WriteFile(config, bytes.Replace(raw, []byte("sockets = false"), []byte("sockets = true"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	f.restart()
	f.thread = ""
	f.exchange("initialize", map[string]any{
		"protocolVersion": "2025-11-25",
		"clientInfo":      map[string]any{"name": "claude-code", "version": "2.1.353"},
	})
	register := func(name string) map[string]any {
		got := f.call("register", map[string]any{
			"name": name, "nonce": "test-watch-" + name, "kind": "persistent", "pid": 45678,
			"harness": "Claude Code", "surface": "claude-desktop",
		})
		if got["agent_id"] == nil || got["token"] == nil {
			t.Fatalf("setup: registration for %s failed: code=%v message=%v hint=%v rpc=%v",
				name, got["code"], got["message"], got["hint"], got["rpc_error"])
		}
		return got
	}
	source := register("original")
	oldID := source["agent_id"].(string)
	waitRecoverySelfWake(t, f, oldID)
	// Leave the old seat with a live credential and watch but free its
	// session binding before claiming the session as the replacement.
	recoveryStdioOK(t, f.call("update", map[string]any{"token": source["token"], "release_session": true}))
	target := register("replacement")
	targetID := target["agent_id"].(string)
	if oldID == targetID {
		t.Fatal("setup: both registrations returned the same seat")
	}
	waitSecondaryRouteClosed(t, f, oldID)
	waitRecoverySelfWake(t, f, targetID)
	lead := recoveryStdioOK(t, f.direct(t, "register", map[string]any{
		"name": "lead", "nonce": "test-watch-lead", "session_id": "other-coordinator-session",
	}))
	if _, err := f.eng.GrantRoleByHuman(t.Context(), lead["agent_id"].(string), core.RoleCoordinator); err != nil {
		t.Fatal(err)
	}
	preview := func() map[string]any {
		return f.direct(t, "merge_agents", map[string]any{
			"token": lead["token"], "agent": oldID, "into": targetID, "dry_run": true,
		})
	}
	if got := preview(); !strings.Contains(fmtResultField(got, "message"), "the replacement's own connection") ||
		!strings.Contains(fmtResultField(got, "hint"), "release_source_watch:true") {
		t.Fatalf("coordinator did not get the same-bridge refusal and release hint: %v", got)
	}
	if got := f.direct(t, "recover_agent", map[string]any{
		"token": target["token"], "agent": oldID, "release_source_watch": true,
	}); got["code"] != "E_INBOX_WATCH_RELEASE" {
		t.Fatalf("direct daemon call should refuse the local release: %v", got)
	}
	if got := f.call("recover_agent", map[string]any{
		"token": source["token"], "agent": oldID, "release_source_watch": true,
	}); got["code"] != "E_INBOX_WATCH_RELEASE" {
		t.Fatalf("the original credential should not act as the replacement: %v", got)
	}
	action := f.call("recover_agent", map[string]any{
		"token": target["token"], "agent": oldID, "release_source_watch": true,
	})
	if action["watch_release_requested"] != true {
		t.Fatalf("replacement did not get a release receipt: %v", action)
	}
	<-time.After(limits.IdleTTL + 150*time.Millisecond)
	if got := preview(); got["mode"] != "recovery_request" {
		t.Fatalf("coordinator still cannot preview after the replacement requested release and waited: %v (release %v)", got, action)
	}
	if alive, _ := f.eng.SelfWaking(targetID); !alive {
		t.Fatal("releasing the source also stopped the replacement's inbox watch")
	}
	recoveryStdioOK(t, f.call("check_in", map[string]any{"token": target["token"]}))
}

func fmtResultField(result map[string]any, key string) string {
	value, _ := result[key].(string)
	return value
}
