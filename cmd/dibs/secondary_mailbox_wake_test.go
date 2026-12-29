// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func TestSecondaryMailboxPresentationAndStatusStayScopedAcrossRestart(t *testing.T) {
	f, first, second, sender, lines := secondaryMailboxFixture(t, true)
	waitRecoverySelfWake(t, f, first)
	waitRecoverySelfWake(t, f, second.id)
	primary := savedRecoveryCredential(t, f, "first-mailbox")
	if primary.Agent != first || primary.Token == "" {
		t.Fatal("setup: missing primary mailbox credential")
	}
	hook := func(event string) {
		t.Helper()
		result := f.direct(t, "hook_poll", map[string]any{
			"session_id": recoveryFixtureThread, "event": event, "stop_hook_active": true,
		})
		assertCustodyCall(t, result, true)
	}
	receive := func(body string) string {
		t.Helper()
		wire := collect(lines, 3, 1600*time.Millisecond)
		if len(wire) != 2 || !strings.Contains(wire[0], `"type":"auth"`) ||
			!strings.Contains(wire[1], `"type":"user"`) || !strings.Contains(wire[1], body) {
			t.Fatalf("wanted one authenticated wake for %q, got %d frames", body, len(wire))
		}
		return wire[1]
	}
	read := func(token, serial any, body string) {
		t.Helper()
		hook("UserPromptSubmit")
		got := f.direct(t, "read_mail", map[string]any{"token": token, "msg_serial": serial, "include_body": true})
		assertCustodyCall(t, got, true)
		if !strings.Contains(string(marshalFixtureResult(t, got)), body) {
			t.Fatal("the recipient did not receive the retained question in its explicit read")
		}
		hook("Stop")
	}
	hook("Stop")
	primaryMail := secondaryMailboxSend(t, f, sender, first, "primary-only-pending")
	receive("primary-only-pending")
	read(primary.Token, primaryMail["msg_serial"], "primary-only-pending")

	old := secondaryMailboxSend(t, f, sender, second.id, "companion-original")
	receive("companion-original")
	read(second.token, old["msg_serial"], "companion-original")
	fresh := secondaryMailboxSend(t, f, sender, second.id, "companion-new")
	primarySerial := uint64(primaryMail["msg_serial"].(float64))
	oldSerial := uint64(old["msg_serial"].(float64))
	freshSerial := uint64(fresh["msg_serial"].(float64))
	want := fmt.Sprintf("Pending: 2 unanswered questions (#%d, #%d).", oldSerial, freshSerial)
	if got := receive("companion-new"); !strings.Contains(got, want) ||
		strings.Contains(got, "companion-original") || strings.Contains(got, fmt.Sprintf("#%d", primarySerial)) {
		t.Fatalf("companion wake must show only its new body and local pending status: %s", got)
	}
	read(second.token, fresh["msg_serial"], "companion-new")
	f.restartBoard()
	waitRecoverySelfWake(t, f, first)
	waitRecoverySelfWake(t, f, second.id)
	if got := collect(lines, 1, 600*time.Millisecond); len(got) != 0 {
		t.Fatal("daemon restart wrote another frame for the already presented mailbox")
	}
	post := secondaryMailboxSend(t, f, sender, second.id, "companion-after-restart")
	postSerial := uint64(post["msg_serial"].(float64))
	want = fmt.Sprintf("Pending: 3 unanswered questions (#%d, #%d, #%d).", oldSerial, freshSerial, postSerial)
	if got := receive("companion-after-restart"); !strings.Contains(got, want) ||
		strings.Contains(got, "companion-original") || strings.Contains(got, "companion-new") ||
		strings.Contains(got, fmt.Sprintf("#%d", primarySerial)) {
		t.Fatalf("after restart, companion wake must show only its new body and local status: %s", got)
	}
}
