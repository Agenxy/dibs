// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"testing"
	"time"
)

func TestUnknownNonceInventoryRetainsOldProcessScope(t *testing.T) {
	cutoff := time.Now().Add(-nonceScopeRetention).Unix()
	use := nonceScopeUse{Kind: "bridge-process", PID: 42, Start: "known-incarnation", LastUsed: cutoff - 1}
	if nonceProcessExpired(nil, use) {
		t.Fatal("unavailable process inventory discarded an old, potentially live credential")
	}
}

func TestNonceMaintenanceDoesNotPruneScopesChangedDuringInventory(t *testing.T) {
	cutoff := time.Now().Add(-nonceScopeRetention).Unix()
	before := nonceScopeUse{Kind: "bridge-process", PID: 42, Start: "old", LastUsed: cutoff - 1}
	changed := before
	changed.Start, changed.LastUsed = "renewed", cutoff+1
	inventory := nonceInventory{
		uses: map[string]nonceScopeUse{"unchanged": before, "changed": before},
		live: map[int]string{99: "other-live-process"},
	}
	uses := map[string]nonceScopeUse{"unchanged": before, "changed": changed, "added": before}
	expired := expiredNonceScopes(uses, cutoff, inventory)
	if !expired["unchanged"] || expired["changed"] || expired["added"] {
		t.Fatalf("stale inventory pruned a concurrent scope, or stopped pruning a proven dead owner: %v", expired)
	}
}
