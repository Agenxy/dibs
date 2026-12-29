// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/mcp"
)

func TestSecondaryMailboxCoalescesOnePhysicalBatch(t *testing.T) {
	f, first, second, sender, lines := secondaryMailboxFixture(t, true)
	waitRecoverySelfWake(t, f, first)
	waitRecoverySelfWake(t, f, second.id)
	gate := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-gate:
		default:
			close(gate)
		}
	})
	before := func() { <-gate }
	f.beforeSocketOffer.Store(&before)
	secondaryMailboxSend(t, f, sender, first, "batch-first-marker")
	secondaryMailboxSend(t, f, sender, second.id, "batch-second-marker")
	close(gate)
	wire := collect(lines, 3, 1800*time.Millisecond)
	if len(wire) != 2 || !strings.Contains(wire[0], `"type":"auth"`) {
		t.Fatalf("wanted exactly one authenticated cohort notice; got %d frames", len(wire))
	}
	for _, marker := range []string{"first-mailbox", "second-mailbox", "batch-first-marker", "batch-second-marker"} {
		if strings.Count(wire[1], marker) != 1 {
			t.Fatalf("one cohort notice must name each mailbox/item once: missing or repeated %q", marker)
		}
	}
}

func TestSecondaryMailboxRejectsGenuineChildPrincipal(t *testing.T) {
	f, first, second, sender, lines := secondaryMailboxFixture(t, true)
	args := map[string]any{"name": "a-genuine-child", "nonce": "synthetic-child-identity", "kind": "ephemeral"}
	folder := principalDirectory(f.dir)
	lane, ok := readPrincipalLane(filepath.Join(folder, "lane-"+recoveryFixtureThread), recoveryFixtureThread)
	if !ok {
		t.Fatal("setup: no current native lane")
	}
	wire := stampPrincipalInput(folder, recoveryFixtureThread, lane, "register", "actual-child-principal", args, time.Now())
	var hook struct {
		Specific struct {
			Input map[string]any `json:"updatedInput"`
		} `json:"hookSpecificOutput"`
	}
	if json.Unmarshal(wire, &hook) != nil || hook.Specific.Input[principalArgument] == nil {
		t.Fatal("setup: no genuine ChildID receipt")
	}
	child := f.call("register", hook.Specific.Input)
	id, ok := child["agent_id"].(string)
	if !ok || child["token"] == nil {
		t.Fatal("setup: child registration failed")
	}
	waitRecoverySelfWake(t, f, first)
	secondaryMailboxSend(t, f, sender, id, "child-must-not-join")
	if got := collect(lines, 1, 500*time.Millisecond); len(got) != 0 {
		t.Fatal("genuine child joined the native caller's socket cohort")
	}
	if live, _ := f.eng.SelfWaking(id); live {
		t.Fatal("unqualified child suppressed daemon delivery")
	}
	// Even a raw harness frame with a valid child token and copied scope
	// cannot invoke the managed bridge's private confirmation control.
	refused := f.exchange(mcp.NativeMailboxMethod, map[string]any{
		"token": child["token"], "logical_session": "claude-child:copied-scope",
	})
	if !strings.Contains(string(refused), "private to the managed bridge") {
		t.Fatal("a harness frame could manufacture native qualification through private control")
	}
	secondaryMailboxSend(t, f, sender, first, "parent-survives-child-refusal")
	expectOneRecoveryWake(t, lines, "parent-survives-child-refusal")
	secondaryMailboxSend(t, f, sender, second.id, "companion-survives-earlier-sorted-child")
	expectOneRecoveryWake(t, lines, "companion-survives-earlier-sorted-child")
}

func TestSecondaryMailboxMoveAndRotationRevokeOldRoute(t *testing.T) {
	for _, action := range []string{"move", "rotate", "stream-end", "release"} {
		t.Run(action, func(t *testing.T) {
			f, first, second, sender, lines := secondaryMailboxFixture(t, true)
			waitRecoverySelfWake(t, f, first)
			waitRecoverySelfWake(t, f, second.id)
			switch action {
			case "move":
				assertCustodyCall(t, f.direct(t, "bind_session", map[string]any{
					"token":      second.token,
					"session_id": "01a10520-0000-7000-8000-000000000099",
				}), true)
			case "rotate":
				// An ordinary same-activation resume is idempotent, not a
				// rotation. Enter the actual private rotation RPC instead.
				logical := (bridgeCredentialCall{session: recoveryFixtureThread}).secondarySession("second-mailbox")
				wire := f.exchange(mcp.CredentialRotationMethod, map[string]any{
					"agent_id": second.id, "token": second.token, "session_id": logical,
					"new_token": strings.Repeat("b", 64), "new_nonce": strings.Repeat("c", 64), "expected_generation": 0,
				})
				var rotated struct {
					Result struct {
						Agent      string `json:"agent_id"`
						Generation int    `json:"credential_generation"`
					} `json:"result"`
				}
				if json.Unmarshal(wire, &rotated) != nil || rotated.Result.Agent != second.id || rotated.Result.Generation != 1 {
					t.Fatal("setup: did not rotate the secondary credential")
				}
			case "stream-end":
				f.stopAndReadStderr()
			case "release":
				res := custodyFixtureCall(t, f, "recover_agent", map[string]any{"agent": second.id, "release_source_watch": true})
				if res["watch_release_requested"] != true {
					t.Fatalf("setup: native source release failed: %v", res)
				}
			}
			waitSecondaryRouteClosed(t, f, second.id)
			res := secondaryMailboxSend(t, f, sender, second.id, "revoked-companion-marker")
			if strings.Contains(fmtResultField(res, "note"), "bridge owns") {
				t.Fatal("receipt still claims a revoked companion route")
			}
			if got := collect(lines, 1, 500*time.Millisecond); len(got) != 0 {
				t.Fatal("revoked companion wrote into the former physical session")
			}
			if action != "stream-end" {
				secondaryMailboxSend(t, f, sender, first, "surviving-mailbox-marker")
				expectOneRecoveryWake(t, lines, "surviving-mailbox-marker")
			}
		})
	}
}

func waitSecondaryRouteClosed(t *testing.T, f *recoveryStdio, id string) {
	t.Helper()
	deadline := time.After(4 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if live, _ := f.eng.SelfWaking(id); !live {
			return
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatal("revoked secondary claim remained live")
		}
	}
}

func TestSecondaryMailboxSurvivesDaemonRestartWithoutANativeTurn(t *testing.T) {
	f, first, second, sender, lines := secondaryMailboxFixture(t, true)
	waitRecoverySelfWake(t, f, first)
	waitRecoverySelfWake(t, f, second.id)
	registrations := f.forwardedRegisters.Load()
	f.restartBoard()
	waitRecoverySelfWake(t, f, first)
	waitRecoverySelfWake(t, f, second.id)
	if f.forwardedRegisters.Load() != registrations {
		t.Fatal("reconfirmation replayed a registration instead of restoring only the ephemeral route")
	}
	secondaryMailboxSend(t, f, sender, second.id, "secondary-after-daemon-restart")
	expectOneRecoveryWake(t, lines, "secondary-after-daemon-restart")
}

func TestSecondaryMailboxRecreatedIDCannotInheritTheRoute(t *testing.T) {
	limits := core.DefaultLimits()
	limits.StaleGrace, limits.ArchiveRetention = 10*time.Millisecond, 10*time.Millisecond
	limits.DormancyMax = 10 * time.Millisecond // persistent seats become dormant before archival
	f, first, second, sender, lines := secondaryMailboxFixture(t, true, limits)
	waitRecoverySelfWake(t, f, first)
	waitRecoverySelfWake(t, f, second.id)
	if _, err := f.eng.Do(t.Context(), &core.Op{Kind: core.OpSweep, StaleAgents: []string{second.id}}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		time.Sleep(25 * time.Millisecond)
		if _, err := f.eng.Do(t.Context(), &core.Op{Kind: core.OpSweep}); err != nil {
			t.Fatal(err)
		}
	}
	board, err := f.eng.Board(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range board["agents"].([]map[string]any) {
		if row["id"] == second.id {
			t.Fatal("setup: former incarnation was not actually purged")
		}
	}
	recreated := f.direct(t, "register", map[string]any{
		"name": "second-mailbox", "nonce": "synthetic-new-incarnation", "kind": "persistent",
		"session_id": "01a10520-0000-7000-8000-000000000088",
	})
	if recreated["agent_id"] != second.id || recreated["token"] == second.token || recreated["token"] == nil {
		t.Fatal("setup: did not reuse the ID for a distinct incarnation")
	}
	waitSecondaryRouteClosed(t, f, second.id)
	secondaryMailboxSend(t, f, sender, second.id, "recreated-incarnation-marker")
	if got := collect(lines, 1, 500*time.Millisecond); len(got) != 0 {
		t.Fatal("new incarnation inherited the former native route")
	}
	secondaryMailboxSend(t, f, sender, first, "primary-after-incarnation-marker")
	expectOneRecoveryWake(t, lines, "primary-after-incarnation-marker")
}
