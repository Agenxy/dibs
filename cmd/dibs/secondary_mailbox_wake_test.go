// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/localtransport"
)

// Enter through the real managed stdio bridge, not a session/claim setter.
// The same native caller intentionally registers two independent mailboxes.
func TestSecondaryMailboxWakeThroughManagedStdio(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("verified Unix credentials")
	}
	t.Run("bridge", func(t *testing.T) {
		f, first, second, sender, lines := secondaryMailboxFixture(t, true)
		waitRecoverySelfWake(t, f, first)
		waitRecoverySelfWake(t, f, second.id)
		primary := secondaryMailboxSend(t, f, sender, first, "primary-socket-control")
		t.Logf("primary receipt: %v", primary["note"])
		expectOneRecoveryWake(t, lines, "primary-socket-control")
		secondary := secondaryMailboxSend(t, f, sender, second.id, "secondary-socket-marker")
		t.Logf("secondary receipt: %v", secondary["note"])
		// Read-only standing names the actual subscription's session. It
		// neither repairs the binding nor consumes the waiting message.
		seat := f.direct(t, "seat_status", map[string]any{"token": second.token, "agent": second.id})
		assertCustodyCall(t, seat, true)
		t.Logf("secondary seat status: %v", seat)
		live, held := f.eng.StreamStanding(t.Context(), second.token.(string), recoveryFixtureThread)
		t.Logf("secondary live=%t holds real session=%t", live, held)
		expectOneRecoveryWake(t, lines, "secondary-socket-marker")
	})
	t.Run("hook", func(t *testing.T) {
		f, first, second, sender, _ := secondaryMailboxFixture(t, false)
		secondaryMailboxSend(t, f, sender, first, "primary-hook-control")
		mail := secondaryMailboxSend(t, f, sender, second.id, "secondary-hook-marker")
		got := f.direct(t, "hook_poll", map[string]any{
			"session_id": recoveryFixtureThread, "event": "SessionStart",
		})
		body := string(marshalFixtureResult(t, got))
		if !strings.Contains(body, "primary-hook-control") {
			t.Fatalf("setup: real-session hook did not reach primary mailbox: %s", body)
		}
		if strings.Contains(body, "secondary-hook-marker") {
			t.Fatalf("primary hook unexpectedly broadened its mailbox projection: %s", body)
		}
		// read_mail itself marks delivery, so observe the private fixture's
		// non-mutating admin projection instead of invalidating the probe.
		retained, err := f.eng.AllMessages(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, message := range retained["messages"].([]*core.Message) {
			if message.Serial == uint64(mail["msg_serial"].(float64)) {
				found = true
				if message.State != core.MsgStatePending || message.DeliveredAt != 0 {
					t.Fatal("primary hook silently consumed secondary mail")
				}
			}
		}
		if !found {
			t.Fatal("fixture lost the secondary message")
		}
	})
}

type secondaryMailboxSeat struct {
	id    string
	token any
}

func secondaryMailboxFixture(t *testing.T, socket bool, limits ...core.Limits) (*recoveryStdio, string, secondaryMailboxSeat, any, <-chan string) {
	t.Helper()
	f, lines := nativeMailboxFixture(t, socket, limits...)
	first := custodyFixtureCall(t, f, "register", map[string]any{"name": "first-mailbox"})
	second := custodyFixtureCall(t, f, "register", map[string]any{
		"name": "second-mailbox", "nonce": "synthetic-second-mailbox-recovery", "kind": "persistent",
	})
	firstID, ok := first["agent_id"].(string)
	secondID, other := second["agent_id"].(string)
	if !ok || !other || firstID == secondID || first["credential_mode"] != "bridge" || second["token"] == nil {
		t.Fatal("setup: real bridge did not establish two independent mailboxes")
	}
	sender := f.direct(t, "register", map[string]any{"name": "fixture-sender", "nonce": "synthetic-fixture-sender"})
	if sender["token"] == nil {
		t.Fatal("setup: sender was not registered")
	}
	t.Logf("primary=%s secondary=%s", firstID, secondID)
	return f, firstID, secondaryMailboxSeat{secondID, second["token"]}, sender["token"], lines
}

func nativeMailboxFixture(t *testing.T, socket bool, limits ...core.Limits) (*recoveryStdio, <-chan string) {
	t.Helper()
	return nativeMailboxFixtureWithProber(t, socket, nil, limits...)
}

func nativeMailboxFixtureWithProber(
	t *testing.T, socket bool, prober engine.Prober, limits ...core.Limits,
) (*recoveryStdio, <-chan string) {
	t.Helper()
	selected := core.DefaultLimits()
	if len(limits) > 0 {
		selected = limits[0]
	}
	f := newRecoveryStdioWithLimits(t, "", "", true, prober, selected)
	t.Setenv("HOME", f.dir)
	var lines <-chan string
	if socket {
		f.wakeSocket = sockPath(t)
		lines = listenLines(t, f.wakeSocket)
		path := filepath.Join(f.dir, "dibs.toml")
		raw, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(raw), "sockets = false") {
			t.Fatal("setup: no explicit socket policy", err)
		}
		if err := os.WriteFile(path, []byte(strings.Replace(string(raw), "sockets = false", "sockets = true", 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		f.restart()
	}
	assertCustodyOpening(t, f.exchange("initialize", map[string]any{
		"protocolVersion": "2025-11-25",
		"clientInfo":      map[string]any{"name": "claude-code", "version": "2.1.353"},
	}), true)
	return f, lines
}

func secondaryMailboxSend(t *testing.T, f *recoveryStdio, sender any, to, body string) map[string]any {
	t.Helper()
	got := f.direct(t, "send", map[string]any{"token": sender, "to": to, "type": "question", "body": body})
	assertCustodyCall(t, got, true)
	return got
}
