// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// A broadcast never pages the person about the seats it cannot reach.
//
// On 2026-12-06 a coordinator broadcast a question to 88 seats. Every one of
// them that Dibs could not wake (finished one-shot runs, cloud-bound threads,
// bindings with no rollout, Claude sessions with no background route) raised
// its own contact alert, so the person was sent about twenty alerts in two
// minutes for one fleet-wide question nobody needed them to act on. The
// coordinator already receives a per-seat delivery note for each of those, and
// is the one who decides whether a seat matters. The same question sent to one
// seat by hand still pages the person, because there it is the only signal.
func TestABroadcastDoesNotPageThePersonForUnreachableSeats(t *testing.T) {
	for _, tc := range []struct {
		name      string
		broadcast bool
		contacts  int
	}{
		{"direct send still escalates", false, 1},
		{"broadcast leg does not", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			s := core.NewState("broadcast-contact", core.DefaultLimits())
			for _, name := range []string{"lead", "closed"} {
				if _, _, err := s.Apply(&core.Op{
					Kind: core.OpRegister, Name: name, NewToken: "tok-" + name,
					AgentKind: core.KindPersistent, Nonce: "nonce-" + name,
				}, now); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := s.Apply(&core.Op{
				Kind: core.OpGrantRole, To: "lead", Mode: core.RoleCoordinator, RoleByHuman: true,
			}, now); err != nil {
				t.Fatal("setup grant:", err)
			}
			e := New(s, &memLedger{}, deadProber{})
			e.SetHumanNotifier(noContactDesktop{})
			ctx, cancel := context.WithCancel(context.Background())
			joined := make(chan struct{})
			go func() { e.Run(ctx); close(joined) }()
			t.Cleanup(func() { cancel(); <-joined })
			// A seat that went quiet an hour ago with no route: what a finished
			// one-shot run or a closed session looks like by the time the
			// coordinator broadcasts. Set on the writer, after boot, so the boot
			// sweep does not archive it first.
			if _, err := e.query(ctx, func() core.Result {
				closed := e.state.Agents["closed"]
				closed.Status = core.StatusDormant
				closed.LastCoordination = now.Add(-time.Hour)
				closed.Agent = &core.AgentInfo{Harness: "terminal harness"}
				delete(e.seen, "closed")
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			if tc.broadcast {
				res, err := e.Broadcast(ctx, "tok-lead", core.MsgQuestion, "fleet question")
				if err != nil || res["delivered"] != 1 {
					t.Fatalf("setup broadcast: %v %v", res, err)
				}
			} else if _, err := e.Do(ctx, &core.Op{
				Kind: core.OpSendMessage, Token: "tok-lead", To: "closed",
				MsgType: core.MsgQuestion, Body: "fleet question",
			}); err != nil {
				t.Fatal("setup send:", err)
			}
			// Arrivals are batched for wakeBurstWindow before the wake decision
			// runs. Wait for the batch to be decided, not for a guessed time,
			// so "no alert" is an answer rather than an early look.
			wait, done := context.WithTimeout(ctx, 5*time.Second)
			defer done()
			tick := time.NewTicker(5 * time.Millisecond)
			defer tick.Stop()
			var r core.Result
			for {
				var err error
				r, err = e.query(wait, func() core.Result {
					return core.Result{
						"route":    e.hasWakeRoute(e.state.Agents["closed"]),
						"batched":  e.wakeBursts["closed"] != nil,
						"contacts": len(e.state.Contacts),
					}
				})
				if err != nil || r["route"] == true {
					t.Fatalf("setup: the recipient has a wake route: %v %v", r, err)
				}
				if r["batched"] == false {
					break
				}
				select {
				case <-tick.C:
				case <-wait.Done():
					t.Fatal("the wake decision for the new mail never ran")
				}
			}
			if r["contacts"] != tc.contacts {
				t.Fatalf("contact alerts = %v, want %d", r["contacts"], tc.contacts)
			}
		})
	}
}
