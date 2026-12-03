// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/antigravity"
	"github.com/agenxy/dibs/internal/core"
)

func TestAntigravityPreflightTimeoutRetriesWithoutFalseContact(t *testing.T) {
	refused := errors.New("fixture workspace mismatch")
	for _, tc := range []struct {
		name     string
		attempts []error
		contact  bool
		sent     int32
	}{
		{"deadline persists", []error{context.DeadlineExceeded, context.DeadlineExceeded}, false, 0},
		{"retry succeeds", []error{context.DeadlineExceeded, nil}, false, 1},
		{"retry proves refusal", []error{context.DeadlineExceeded, refused}, true, 0},
		{"definite refusal", []error{refused}, true, 0},
		{"cancelled", []error{context.Canceled}, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var called, sent atomic.Int32
			first := make(chan struct{}, 1)
			old := prepareAntigravity
			prepareAntigravity = func(context.Context, string, string) (func(context.Context, string) error, error) {
				attempt := int(called.Add(1)) - 1
				if attempt == 0 {
					first <- struct{}{}
				}
				if attempt >= len(tc.attempts) {
					return nil, errors.New("unexpected preflight attempt")
				}
				if err := tc.attempts[attempt]; err != nil {
					return nil, err
				}
				return func(context.Context, string) error { sent.Add(1); return nil }, nil
			}
			t.Cleanup(func() { prepareAntigravity = old })
			e := New(core.NewState("test", core.DefaultLimits()), &memLedger{}, deadProber{})
			ctx, cancel := context.WithCancel(t.Context())
			go e.Run(ctx)
			t.Cleanup(func() { cancel(); <-e.Done() })
			worker := contactReplayDo(t, e, ctx, &core.Op{
				Kind: core.OpRegister, Name: "worker", AgentKind: core.KindPersistent, SessionAlias: approvalTestConversation,
				Agent: &core.AgentInfo{Harness: antigravity.Client, HostID: e.HostID()},
			})["token"].(string)
			e.BindAntigravity(ctx, worker, approvalTestConversation)
			sender := registerAgent(t, e, "sender")
			sleepAntigravitySendRecipient(t, e, ctx)
			serial := contactReplayDo(t, e, ctx, &core.Op{
				Kind: core.OpSendMessage, Token: sender, To: "worker", MsgType: core.MsgQuestion, Body: "fixture",
			})["msg_serial"].(uint64)
			select {
			case <-first:
			case <-time.After(5 * time.Second):
				t.Fatal("setup: no actual wake preflight")
			}
			waitWakeDone(t, e, "worker")
			if int(called.Load()) != len(tc.attempts) || sent.Load() != tc.sent {
				t.Errorf("preflight attempts=%d, submissions=%d; want %d and %d", called.Load(), sent.Load(), len(tc.attempts), tc.sent)
			}
			_, err := e.query(ctx, func() core.Result {
				if got := e.state.Messages[serial].ContactEscalatedAt != 0; got != tc.contact {
					t.Errorf("human contact=%v, want %v", got, tc.contact)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAntigravityEarlyQuietAcceptanceWaitsForSweep(t *testing.T) {
	if _, err := os.Stat("/usr/bin/sqlite3"); os.IsNotExist(err) {
		t.Skip("system sqlite3 is unavailable")
	}
	writeAntigravityApprovalConversation(t, "(1,132,3)", false)
	f := newBusyAntigravityFixture(t)
	first := f.send(t, "first unread")
	f.send(t, "second unread")
	deferral := f.requireContactDeferral(t, 0)
	next, _ := deferral["next_check_at"].(time.Time)
	if !next.After(time.Now().Add(77 * time.Second)) {
		t.Fatalf("quiet recheck at %v would repeat the reported early contact", next)
	}
	f.recheck(t, deferral)
	select {
	case m := <-f.posted:
		if m.Contact == nil || m.Contact.Message != first {
			t.Fatalf("unexpected contact after quiet grace: %v", m.Contact)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stable quiet after the grace did not contact for unread mail")
	}
}

func TestAntigravityUnknownAcceptanceDoesNotPage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newBusyAntigravityFixture(t)
	f.send(t, "first unread")
	f.send(t, "second unread")
	f.recheck(t, f.requireContactDeferral(t, 0))
	f.requireContactDeferral(t, 0)
}

func (f busyAntigravityFixture) requireContactDeferral(t *testing.T, priorContact uint64) core.Result {
	t.Helper()
	diag, err := f.e.DiagnoseWake(f.ctx, f.sender, "worker")
	deferral, _ := diag["contact_deferred"].(core.Result)
	latest, _ := diag["contact_escalation"].(core.Result)
	unexpectedContact := latest != nil && latest["state"] != "resolved" && latest["contact_serial"] != priorContact
	if err != nil || deferral["next_check_at"] == nil || unexpectedContact {
		t.Fatalf("contact should be deferred: %v / %v", diag, err)
	}
	select {
	case <-f.posted:
		t.Fatal("posted an early or unknown contact")
	default:
	}
	return deferral
}

func TestAntigravityPreflightSerializesWakesToTheLocalHub(t *testing.T) {
	const first = "01a10520-0000-7000-8000-000000000097"
	const second = "01a10520-0000-7000-8000-000000000098"
	entered, release := make(chan string, 2), make(chan struct{})
	old := prepareAntigravity
	prepareAntigravity = func(ctx context.Context, id string, _ string) (func(context.Context, string) error, error) {
		entered <- id
		if id == first {
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return func(context.Context, string) error { return nil }, nil
	}
	t.Cleanup(func() { prepareAntigravity = old })
	e := New(core.NewState("test", core.DefaultLimits()), &memLedger{}, deadProber{})
	ctx, cancel := context.WithCancel(t.Context())
	go e.Run(ctx)
	t.Cleanup(func() { cancel(); <-e.Done() })
	for _, target := range []struct{ name, id string }{{"worker", first}, {"second", second}} {
		token := contactReplayDo(t, e, ctx, &core.Op{
			Kind: core.OpRegister, Name: target.name, AgentKind: core.KindPersistent, SessionAlias: target.id,
			Agent: &core.AgentInfo{Harness: antigravity.Client, HostID: e.HostID()},
		})["token"].(string)
		e.BindAntigravity(ctx, token, target.id)
	}
	sender := registerAgent(t, e, "sender")
	contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpSweep, DeadAgents: []string{"worker", "second"}})
	for _, target := range []struct{ name, id string }{{"worker", first}, {"second", second}} {
		contactReplayDo(t, e, ctx, &core.Op{
			Kind: core.OpSendMessage, Token: sender, To: target.name, MsgType: core.MsgQuestion, Body: "fixture",
		})
		if target.id == first {
			requireAntigravityPreflight(t, entered, first)
		}
	}
	deadline := time.After(5 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		e.wakers.mu.Lock()
		running := e.wakers.running["second"]
		e.wakers.mu.Unlock()
		if running {
			break
		}
		select {
		case <-entered:
			t.Fatal("second preflight entered the hub while the first was held")
		case <-tick.C:
		case <-deadline:
			t.Fatal("setup: the second wake was not scheduled")
		}
	}
	select {
	case <-entered:
		t.Fatal("second preflight entered the hub while the first was held")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	requireAntigravityPreflight(t, entered, second)
	waitWakeDone(t, e, "worker")
	waitWakeDone(t, e, "second")
}

func requireAntigravityPreflight(t *testing.T, entered <-chan string, want string) {
	t.Helper()
	select {
	case id := <-entered:
		if id != want {
			t.Fatalf("preflight used conversation %q, want %q", id, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("preflight did not reach the hub")
	}
}
