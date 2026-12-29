// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// The real bridge must require an affirmative companion capability, not treat
// an older daemon's missing private method as permission to suppress delivery.
// Only that response is substituted; lifecycle, subscription, send and socket
// transport enter the production fixture. This is not a complete old-daemon run.
func TestSecondaryMailboxUnsupportedConfirmationCannotClaimTheRoute(t *testing.T) {
	f, lines := nativeMailboxFixture(t, true)
	var confirmations atomic.Int32
	unsupported := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		confirmations.Add(1)
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":"dibs-native-mailbox","error":{"code":-32601,"message":"Method not found"}}`)
	}))
	f.nativeMailboxAPI.Store(&unsupported)
	first := custodyFixtureCall(t, f, "register", map[string]any{"name": "primary-control"})
	firstID, ok := first["agent_id"].(string)
	if !ok {
		t.Fatal("setup: primary registration failed")
	}
	waitRecoverySelfWake(t, f, firstID)
	sender := f.direct(t, "register", map[string]any{"name": "fixture-sender", "nonce": "compat-sender"})
	assertCustodyCall(t, sender, true)
	secondaryMailboxSend(t, f, sender["token"], firstID, "supported-primary-control")
	expectOneRecoveryWake(t, lines, "supported-primary-control")
	second := custodyFixtureCall(t, f, "register", map[string]any{
		"name": "unsupported-companion", "nonce": "compat-companion", "kind": "persistent",
	})
	secondID, ok := second["agent_id"].(string)
	if !ok || secondID == firstID || second["token"] == nil {
		t.Fatal("setup: no independent companion mailbox")
	}
	for deadline := time.Now().Add(3 * time.Second); confirmations.Load() < 2; {
		if time.Now().After(deadline) {
			t.Fatal("setup: both actual private confirmation calls were not observed")
		}
		time.Sleep(time.Millisecond)
	}
	secondaryMailboxSend(t, f, sender["token"], secondID, "unsupported-companion-marker")
	wire := collect(lines, 2, 800*time.Millisecond)
	live, _ := f.eng.SelfWaking(secondID)
	if live || len(wire) != 0 {
		t.Fatal("unsupported companion confirmation acquired a suppression or delivery route")
	}
}
