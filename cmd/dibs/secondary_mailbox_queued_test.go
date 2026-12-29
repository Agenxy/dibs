// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"strings"
	"sync"
	"testing"
	"time"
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
	secondaryMailboxSend(t, f, sender, second.id, "released-queued-marker")
	select {
	case <-entered:
	case <-time.After(4 * time.Second):
		t.Fatal("setup: no real queued refresh")
	}
	res := custodyFixtureCall(t, f, "recover_agent", map[string]any{"agent": second.id, "release_source_watch": true})
	if res["watch_release_requested"] != true {
		t.Fatal("setup: could not release queued source")
	}
	release()
	waitSecondaryRouteClosed(t, f, second.id)
	if got := collect(lines, 1, 500*time.Millisecond); len(got) != 0 {
		t.Fatal("released mailbox rode an earlier queued socket offer")
	}
	secondaryMailboxSend(t, f, sender, first, "primary-after-queued-release")
	wire := collect(lines, 3, 1600*time.Millisecond)
	if len(wire) != 2 || !strings.Contains(wire[1], "primary-after-queued-release") ||
		strings.Contains(wire[1], "released-queued-marker") {
		t.Fatal("queued release leaked a removed member or starved the surviving mailbox")
	}
}

func TestSecondaryMailboxTakeoverDoesNotReuseTheOldBridgesQualification(t *testing.T) {
	f, first, second, sender, lines := secondaryMailboxFixture(t, true)
	waitRecoverySelfWake(t, f, first)
	waitRecoverySelfWake(t, f, second.id)
	// Keep the original process alive. A second real bridge, not a label or
	// PID setter, takes the native principal lane and opens only the primary.
	f.startBridge(t, "", "", true)
	initializeRefusedResumeBridge(t, f)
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
