// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/mcp"
	"github.com/agenxy/dibs/internal/procinfo"
)

type nativeRecoveryProcess struct{}

func (nativeRecoveryProcess) Alive(pid int) bool {
	_, err := procinfo.Inspect(pid)
	return err == nil
}

func (nativeRecoveryProcess) StartMillis(pid int) (int64, bool) {
	started, err := procinfo.Start(pid)
	return started.UnixMilli(), err == nil
}

func TestSecondaryMailboxReleasedSourceIdlesWhileOtherAgentsWrite(t *testing.T) {
	limits := core.DefaultLimits()
	limits.IdleTTL = 500 * time.Millisecond
	f, _ := nativeMailboxFixtureWithProber(t, true, nativeRecoveryProcess{}, limits)
	custodyFixtureCall(t, f, "register", map[string]any{"name": "primary"})
	opened := custodyFixtureCall(t, f, "register", map[string]any{
		"name": "native-source", "nonce": "synthetic-source-recovery", "kind": "persistent",
		"harness": "Claude Code", "surface": "claude-desktop", "pid": os.Getpid(),
	})
	sourceID, ok := opened["agent_id"].(string)
	if !ok || opened["token"] == nil {
		t.Fatal("setup: no separate native source")
	}
	source := secondaryMailboxSeat{sourceID, opened["token"]}
	waitRecoverySelfWake(t, f, source.id)
	survivor := custodyFixtureCall(t, f, "register", map[string]any{
		"name": "native-replacement", "nonce": "synthetic-replacement-recovery", "kind": "persistent",
		"harness": "Claude Code", "surface": "claude-desktop", "pid": os.Getpid(),
	})
	into, ok := survivor["agent_id"].(string)
	if !ok || survivor["token"] == nil {
		t.Fatal("setup: no separate replacement mailbox")
	}
	waitRecoverySelfWake(t, f, into)
	lead := f.direct(t, "register", map[string]any{
		"name": "independent-lead", "nonce": "independent-lead-recovery", "session_id": "independent-lead-session",
	})
	assertCustodyCall(t, lead, true)
	if _, err := f.eng.GrantRoleByHuman(t.Context(), lead["agent_id"].(string), core.RoleCoordinator); err != nil {
		t.Fatal(err)
	}
	preview := func() map[string]any {
		return f.direct(t, "merge_agents", map[string]any{
			"token": lead["token"], "agent": source.id, "into": into, "dry_run": true,
		})
	}
	if got := preview(); !strings.Contains(fmtResultField(got, "message"), "replacement's own connection") {
		t.Fatalf("setup: native pair did not reach source-watch recovery guard: %v", got)
	}
	released := custodyFixtureCall(t, f, "recover_agent", map[string]any{
		"token": survivor["token"], "agent": source.id, "release_source_watch": true,
	})
	if released["watch_release_requested"] != true {
		t.Fatal("setup: source-watch release failed")
	}
	// Real operations throughout the full idle window; neither the source's
	// token nor a source-observing read is used after its own stream closes.
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	end := time.After(limits.IdleTTL + 250*time.Millisecond)
	ops := 0
writeLoop:
	for {
		select {
		case <-tick.C:
			got := f.direct(t, "update", map[string]any{
				"token": lead["token"], "description": fmt.Sprintf("unrelated write %d", ops),
			})
			assertCustodyCall(t, got, true)
			ops++
		case <-end:
			break writeLoop
		}
	}
	if ops < 2 {
		t.Fatal("setup: unrelated operations did not span the idle window")
	}
	if got := preview(); got["mode"] != "recovery_request" {
		t.Fatalf("passive native binding checks prevented a released source's idle recovery: %v", got)
	}
}

func TestSecondaryMailboxNativeOwnerFencesAnOlderPrimarySubscription(t *testing.T) {
	f, first, _, sender, lines := secondaryMailboxFixture(t, true)
	waitRecoverySelfWake(t, f, first)
	credential := savedRecoveryCredential(t, f, "first-mailbox")
	if credential.Agent != first || credential.Token == "" {
		t.Fatal("setup: no fixture-owned primary credential")
	}
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": "legacy-primary", "method": "subscriptions/listen",
		"params": map[string]any{
			"_meta": map[string]any{
				"com.dibs/token": credential.Token, mcp.SessionMetaKey: recoveryFixtureThread,
				mcp.SelfWakeMetaKey: true, mcp.SelfWakeClaimMetaKey: "legacy-primary-fixture",
			},
			"notifications": map[string]any{"resourceSubscriptions": []string{"dibs://inbox"}},
		},
	})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, f.srv.URL, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	resp, err := f.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	legacy := make(chan string, 16)
	go func() {
		defer close(legacy)
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			if line := scanner.Text(); strings.HasPrefix(line, "data: ") {
				legacy <- line
			}
		}
	}()
	ack := collect(legacy, 1, time.Second)
	if len(ack) != 1 || !strings.Contains(ack[0], "subscriptions/acknowledged") {
		t.Fatal("setup: actual older primary subscription did not open")
	}
	secondaryMailboxSend(t, f, sender, first, "one-native-owner-marker")
	expectOneRecoveryWake(t, lines, "one-native-owner-marker")
	if got := collect(legacy, 1, 600*time.Millisecond); len(got) != 0 {
		t.Fatal("a superseded legacy primary subscription still received a wake notification")
	}
}
