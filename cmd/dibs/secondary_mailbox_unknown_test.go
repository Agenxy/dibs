// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSecondaryMailboxTransientSidecarReadDoesNotLoseWaitingMail(t *testing.T) {
	for _, seat := range []string{"primary", "companion"} {
		for _, phase := range []string{"frame", "flush"} {
			for _, fault := range []string{"missing", "partial"} {
				t.Run(seat+"/"+phase+"/"+fault, func(t *testing.T) {
					testSecondaryTransientSidecar(t, seat, phase, fault)
				})
			}
		}
	}
}

func testSecondaryTransientSidecar(t *testing.T, seat, phase, fault string) {
	t.Helper()
	f, first, second, sender, lines := secondaryMailboxFixture(t, true)
	waitRecoverySelfWake(t, f, first)
	waitRecoverySelfWake(t, f, second.id)
	target := first
	if seat == "companion" {
		target = second.id
	}
	sidecar := filepath.Join(f.dir, ".claude", "sessions", strconv.Itoa(os.Getpid())+".json")
	original, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatal("setup: no parent sidecar", err)
	}
	restore := sync.OnceFunc(func() {
		if err := os.WriteFile(sidecar, original, 0o600); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(restore)
	breakSidecar := func() {
		t.Helper()
		if fault == "missing" {
			if err := os.Remove(sidecar); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(sidecar, []byte(`{"sessionId":`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	observed := make(chan struct{})
	if phase == "frame" {
		after := func() { close(observed) }
		f.afterInboxFrame.Store(&after)
		breakSidecar()
	} else {
		before := func() { close(observed); <-gate }
		f.beforeSocketOffer.Store(&before)
	}
	secondaryMailboxSend(t, f, sender, target, "waiting-across-unknown-sidecar")
	deadline := time.After(3 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
awaitFrame:
	for {
		select {
		case <-observed:
			break awaitFrame
		case <-tick.C:
			for _, id := range []string{first, second.id} {
				if live, _ := f.eng.SelfWaking(id); !live {
					t.Fatal("temporary sidecar uncertainty revoked a live native mailbox")
				}
			}
		case <-deadline:
			t.Fatal("setup: production notification/flush did not reach the fixture barrier")
		}
	}
	if phase == "flush" {
		breakSidecar()
		release()
	}
	if got := collect(lines, 1, 450*time.Millisecond); len(got) != 0 {
		t.Fatal("an unknown native identity still permitted a socket write")
	}
	for _, id := range []string{first, second.id} {
		if live, _ := f.eng.SelfWaking(id); !live {
			t.Fatal("temporary sidecar uncertainty revoked a live native mailbox")
		}
	}
	restore()
	// No new lifecycle call or event: the original pending arrival survives.
	wire := collect(lines, 3, 2300*time.Millisecond)
	if len(wire) != 2 || !strings.Contains(wire[1], "waiting-across-unknown-sidecar") {
		t.Fatal("temporary sidecar uncertainty permanently lost the waiting mailbox notice")
	}
}

func TestSecondaryMailboxNativeConfirmationRetriesAfterTransientDaemonFailure(t *testing.T) {
	f, lines := nativeMailboxFixture(t, true)
	var refused atomic.Int32
	temporary := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		refused.Add(1)
		f.nativeMailboxAPI.Store(nil)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	f.nativeMailboxAPI.Store(&temporary)
	primary := custodyFixtureCall(t, f, "register", map[string]any{"name": "retry-primary"})
	id, ok := primary["agent_id"].(string)
	if !ok {
		t.Fatal("setup: primary registration failed")
	}
	registrations := f.forwardedRegisters.Load()
	waitRecoverySelfWake(t, f, id)
	if refused.Load() != 1 || f.forwardedRegisters.Load() != registrations {
		t.Fatal("confirmation retry was not isolated from lifecycle replay")
	}
	sender := f.direct(t, "register", map[string]any{"name": "sender", "nonce": "confirmation-retry-sender"})
	assertCustodyCall(t, sender, true)
	secondaryMailboxSend(t, f, sender["token"], id, "after-transient-confirmation")
	expectOneRecoveryWake(t, lines, "after-transient-confirmation")
}
