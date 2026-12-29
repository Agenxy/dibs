// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestSecondaryMailboxReleaseFencesAQueuedOffer(t *testing.T) {
	f, first, second, sender, lines := secondaryMailboxFixture(t, true)
	waitRecoverySelfWake(t, f, first)
	waitRecoverySelfWake(t, f, second.id)
	entered, gate := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	before := func() { close(entered); <-gate }
	f.beforeSocketOffer.Store(&before)
	secondaryMailboxSend(t, f, sender, first, "primary-before-queued-release")
	select {
	case <-entered:
	case <-time.After(4 * time.Second):
		t.Fatal("setup: no real queued refresh")
	}
	secondaryMailboxSend(t, f, sender, second.id, "released-queued-marker")
	res := custodyFixtureCall(t, f, "recover_agent", map[string]any{"agent": second.id, "release_source_watch": true})
	if res["watch_release_requested"] != true {
		t.Fatal("setup: could not release queued source")
	}
	release()
	waitSecondaryRouteClosed(t, f, second.id)
	// No new event rescues the primary: its original queued arrival must be
	// rebuilt after the cohort changed, while the released member stays out.
	wire := collect(lines, 3, 1600*time.Millisecond)
	if len(wire) != 2 || !strings.Contains(wire[1], "primary-before-queued-release") ||
		strings.Contains(wire[1], "released-queued-marker") {
		t.Fatal("queued release leaked a removed member or starved the surviving mailbox")
	}
}

func TestSecondaryMailboxTakeoverDoesNotReuseTheOldBridgesQualification(t *testing.T) {
	f, first, second, sender, lines := secondaryMailboxFixture(t, true)
	waitRecoverySelfWake(t, f, first)
	waitRecoverySelfWake(t, f, second.id)
	// Keep the original process alive. A second real bridge, not a label or
	// PID setter, is refused that occupied lane. After the old owner exits,
	// it can acquire the lane but must qualify its own mailboxes afresh.
	stopOriginal := f.stopAndReadStderr
	f.startBridge(t, "", "", true)
	assertCustodyOpening(t, f.exchange("initialize", map[string]any{
		"protocolVersion": "2025-11-25",
		"clientInfo":      map[string]any{"name": "claude-code", "version": "2.1.353"},
	}), false)
	stopOriginal()
	f.exchange("tools/list", nil) // the request boundary can now publish its own native lane
	primary := custodyFixtureCall(t, f, "register", map[string]any{"name": "first-mailbox"})
	if primary["agent_id"] != first {
		t.Fatal("setup: takeover did not open the original primary")
	}
	waitRecoverySelfWake(t, f, first)
	waitSecondaryRouteClosed(t, f, second.id)
	secondaryMailboxSend(t, f, sender, second.id, "old-bridge-companion-must-wait")
	if got := collect(lines, 1, 500*time.Millisecond); len(got) != 0 {
		t.Fatal("another bridge reused the former bridge's companion qualification")
	}
	secondaryMailboxSend(t, f, sender, first, "takeover-primary-marker")
	wire := collect(lines, 3, 1600*time.Millisecond)
	if len(wire) != 2 || !strings.Contains(wire[1], "takeover-primary-marker") ||
		strings.Contains(wire[1], "old-bridge-companion-must-wait") {
		t.Fatal("takeover duplicated delivery or widened the new bridge's cohort")
	}
}

func TestSecondaryMailboxNewBusyMailIsNotCoveredByThePrimaryHook(t *testing.T) {
	f, first, second, sender, lines := secondaryMailboxFixture(t, true)
	waitRecoverySelfWake(t, f, first)
	waitRecoverySelfWake(t, f, second.id)
	f.direct(t, "hook_poll", map[string]any{"session_id": recoveryFixtureThread, "event": "UserPromptSubmit"})
	secondaryMailboxSend(t, f, sender, first, "busy-primary-marker")
	expectOneRecoveryWake(t, lines, "busy-primary-marker")
	// FYI presentation has a durable exact-item marker. A fresh socket
	// digest is not a valid read probe: written-item dedupe intentionally
	// makes it empty even before a message has been presented to the model.
	mail := f.direct(t, "send", map[string]any{
		"token": sender, "to": second.id,
		"type": "notify", "priority": "high", "body": "busy-companion-marker",
	})
	assertCustodyCall(t, mail, true)
	expectOneRecoveryWake(t, lines, "busy-companion-marker")
	hook := f.direct(t, "hook_poll", map[string]any{"session_id": recoveryFixtureThread, "event": "SessionStart"})
	if strings.Contains(string(marshalFixtureResult(t, hook)), "busy-companion-marker") {
		t.Fatal("primary-only hook widened its projection")
	}
	observed, err := f.eng.AllMessages(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, message := range observed["messages"].([]*core.Message) {
		if message.Serial == uint64(mail["msg_serial"].(float64)) {
			found = true
			if message.DeliveredAt != 0 || message.NotifyAnnouncedAt != 0 {
				t.Fatal("primary turn consumed companion mail its hook never showed")
			}
		}
	}
	if !found {
		t.Fatal("fixture lost companion mail")
	}
}
