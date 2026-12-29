// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestSelfWakeUnknownBudgetSurvivesEventsButClearsOnAWrite(t *testing.T) {
	synctest.Test(t, testSelfWakeUnknownBudget)
}

func testSelfWakeUnknownBudget(t *testing.T) {
	unknown, surrenders := true, 0
	w := &selfWaker{currentFn: func() error {
		if unknown {
			return errWakeIdentityUnknown
		}
		return nil
	}, deliverFn: func(string) error { return nil }}
	w.surrenderFn = func() { surrenders++ }
	for range selfWakeUnknownLimit - 1 {
		if err := w.wake("new event"); !errors.Is(err, errWakeIdentityUnknown) {
			t.Fatal("setup: no unknown evidence")
		}
	}
	if !w.canReach() || surrenders != 0 {
		t.Fatal("unknown surrendered before its fixed evaluation budget")
	}
	unknown = false
	if err := w.wake("confirmed write"); err != nil {
		t.Fatal(err)
	}
	unknown = true
	for range selfWakeUnknownLimit - 1 {
		_ = w.wake("another new event")
	}
	if !w.canReach() || surrenders != 0 {
		t.Fatal("a confirmed write did not reset the unknown budget")
	}
	_ = w.wake("tenth unresolved evaluation before the elapsed floor")
	if !w.canReach() || surrenders != 0 {
		t.Fatal("new arrivals exhausted the unknown grace before a minute")
	}
	<-time.After(time.Minute)
	_ = w.wake("unresolved evaluation after the elapsed floor")
	if w.canReach() || surrenders != 1 || w.timer != nil {
		t.Fatal("permanent unknown did not surrender once without adding a timer")
	}
}

func TestSecondaryMailboxPermanentUnknownSurrendersToFallback(t *testing.T) {
	t.Setenv("DIBS_TEST_UNKNOWN_FAST", "1")
	for _, seat := range []string{"primary", "companion"} {
		t.Run(seat, func(t *testing.T) {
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
				t.Fatal(err)
			}
			if err := os.WriteFile(sidecar, []byte(`{"sessionId":`), 0o600); err != nil {
				t.Fatal(err)
			}
			mail := secondaryMailboxSend(t, f, sender, target, "permanently-unknown-waiting-mail")
			deadline := time.After(4 * time.Second)
			tick := time.NewTicker(10 * time.Millisecond)
			defer tick.Stop()
			for {
				primary, _ := f.eng.SelfWaking(first)
				companion, _ := f.eng.SelfWaking(second.id)
				if !primary && !companion {
					break
				}
				select {
				case <-tick.C:
				case <-deadline:
					t.Fatal("permanent unknown kept the bridge's suppression claim past the retry bound")
				}
			}
			if got := collect(lines, 1, 250*time.Millisecond); len(got) != 0 {
				t.Fatal("the unknown bridge wrote mail instead of surrendering")
			}
			stop := func() string {
				return string(marshalFixtureResult(t, f.direct(t, "hook_poll", map[string]any{
					"session_id": recoveryFixtureThread, "event": "Stop",
				})))
			}
			firstStop := stop()
			if seat == "primary" {
				if strings.Count(firstStop, "permanently-unknown-waiting-mail") != 1 ||
					strings.Contains(stop(), "permanently-unknown-waiting-mail") {
					t.Fatal("the real primary Stop fallback did not present the waiting mail exactly once")
				}
			} else {
				if strings.Contains(firstStop, "permanently-unknown-waiting-mail") {
					t.Fatal("unknown surrender widened the primary hook to companion mail")
				}
				view, err := f.eng.AllMessages(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				found := false
				for _, message := range view["messages"].([]*core.Message) {
					if message.Serial == uint64(mail["msg_serial"].(float64)) {
						found = message.State == core.MsgStatePending && message.DeliveredAt == 0
					}
				}
				if !found {
					t.Fatal("unknown surrender consumed or lost the companion's unpresented mail")
				}
				receipt := secondaryMailboxSend(t, f, sender, second.id, "waiting-for-verified-caller")
				if strings.Contains(fmtResultField(receipt, "note"), "bridge owns") {
					t.Fatal("the sender was promised a surrendered companion route")
				}
				if err := os.WriteFile(sidecar, original, 0o600); err != nil {
					t.Fatal(err)
				}
				assertCustodyCall(t, f.direct(t, "update", map[string]any{
					"token": second.token, "description": "daemon contact is not native caller qualification",
				}), true)
				if live, _ := f.eng.SelfWaking(second.id); live {
					t.Fatal("readable evidence or a raw daemon call reclaimed the companion route")
				}
				custodyFixtureCall(t, f, "update", map[string]any{
					"token": second.token, "description": "completed native caller contact after surrender",
				})
				waitRecoverySelfWake(t, f, second.id)
				wire := collect(lines, 3, 2300*time.Millisecond)
				if len(wire) != 2 || strings.Count(wire[1], "permanently-unknown-waiting-mail") != 1 ||
					strings.Count(wire[1], "waiting-for-verified-caller") != 1 {
					t.Fatal("the completed verified caller did not restore the companion stream exactly once")
				}
			}
			stderr := f.stopAndReadStderr()
			if strings.Count(stderr, "native identity stayed unknown; giving the session socket back") != 1 {
				t.Fatal("permanent unknown must log exactly one surrender warning")
			}
		})
	}
}
