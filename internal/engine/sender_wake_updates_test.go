// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

func TestSenderWakeQueueUpdatesSettle(t *testing.T) {
	for _, event := range []string{"read", "ack", "respond", "withdraw", "turn ended"} {
		t.Run(event, func(t *testing.T) {
			f := newAcceptedContactFixture(t)
			kind := core.MsgRequest
			if event == "ack" {
				kind = core.MsgNotify
			}
			id, _ := f.send(t, kind, 1)
			watch := stopSenderWakeWatcher(t, f)
			turn := senderWakeTestTurn()
			f.e.observeSenderWake(f.ctx, "worker", watch, turn)
			f.requireQueuedUpdates(t, 1)
			switch event {
			case "read":
				if _, err := f.e.Inbox(f.ctx, f.worker); err != nil {
					t.Fatal(err)
				}
			case "ack":
				f.senderWakeOp(t, &core.Op{Kind: core.OpAckMessage, Token: f.worker, MsgSerial: id})
			case "respond":
				f.senderWakeOp(t, &core.Op{Kind: core.OpRespond, Token: f.worker, MsgSerial: id, Disposition: "approve"})
			case "withdraw":
				f.senderWakeOp(t, &core.Op{Kind: core.OpRespond, Token: f.sender, MsgSerial: id, Disposition: "withdraw"})
			case "turn ended":
				turn.State, turn.ObservedAt = harnessenv.TurnBetween, time.Now()
				f.e.observeSenderWake(f.ctx, "worker", watch, turn)
			}
			f.requireQueuedUpdates(t, 0)
		})
	}
}

func TestSenderInboxPresentsOneUpdateForTheRunningTurn(t *testing.T) {
	f := newAcceptedContactFixture(t)
	f.send(t, core.MsgNotify, 1)
	f.send(t, core.MsgNotify, 2)
	watch := stopSenderWakeWatcher(t, f)
	turn := senderWakeTestTurn()
	f.e.observeSenderWake(f.ctx, "worker", watch, turn)
	check := func(want int) {
		t.Helper()
		got, err := f.e.Inbox(f.ctx, f.sender)
		if err != nil {
			t.Fatal(err)
		}
		text := fmt.Sprint(got["agent_updates"])
		if strings.Count(text, "queued behind a running turn") != want ||
			(want > 0 && !strings.Contains(text, "2 messages to worker")) {
			t.Fatalf("sender inbox did not show the expected grouped update: %v", got["agent_updates"])
		}
	}
	check(1)
	check(0)
	f.e.observeSenderWake(f.ctx, "worker", watch, turn)
	check(0)
}

func TestSenderInboxUsesRecentMailboxPollForAnOldQueuedWake(t *testing.T) {
	f := newAcceptedContactFixture(t)
	id, _ := f.send(t, core.MsgNotify, 1)
	ask, _ := f.send(t, core.MsgRequest, 2)
	watch := stopSenderWakeWatcher(t, f)
	turn := senderWakeTestTurn()
	turn.StartedAt = turn.ObservedAt.Add(-2 * time.Hour)
	if _, err := f.e.query(f.ctx, func() core.Result {
		r := watch.items[id]
		if r == nil {
			t.Error("setup: missing per-message receipt")
			return nil
		}
		// Inject the aged queue observation at its existing I/O boundary;
		// build the mailbox poll and sender view through their real entries.
		r.retained = true
		r.queued = turn.ObservedAt.Add(-90 * time.Minute)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.e.observeSenderWake(f.ctx, "worker", watch, turn)
	f.requireQueuedUpdates(t, 1)
	checkpoint := f.senderWakeOp(t, &core.Op{
		Kind: core.OpAckBoard, Token: f.worker, MailboxPage: true, MailboxLimit: 1,
	})
	items, _ := checkpoint["inbox"].([]core.Result)
	if len(items) != 1 || items[0]["serial"] != ask {
		t.Fatalf("setup: checkpoint must leave the notify unread: %v", items)
	}
	got, err := f.e.Inbox(f.ctx, f.sender)
	if err != nil {
		t.Fatal(err)
	}
	updates := fmt.Sprint(got["agent_updates"])
	if !strings.Contains(updates, "next inbox poll (last poll ") || strings.Contains(updates, "covered by the wake") {
		t.Fatalf("old queued wake did not report the active mailbox poll: %s", updates)
	}
}

func TestSenderCanAckQueueUpdateAfterNotifyLeavesRetention(t *testing.T) {
	f := newAcceptedContactFixture(t)
	id, _ := f.send(t, core.MsgNotify, 1)
	watch := stopSenderWakeWatcher(t, f)
	f.e.observeSenderWake(f.ctx, "worker", watch, senderWakeTestTurn())
	f.requireQueuedUpdates(t, 1)
	f.senderWakeOp(t, &core.Op{Kind: core.OpAckMessage, Token: f.worker, MsgSerial: id})
	if _, err := f.e.query(f.ctx, func() core.Result {
		f.e.sweep(time.Now().Add(1 * time.Hour))
		if f.e.state.Messages[id] != nil {
			return core.Result{"error": fmt.Errorf("setup: consumed notify still retained")}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, err := f.e.Do(f.ctx, &core.Op{Kind: core.OpAckMessage, Token: f.worker, MsgSerial: id})
	var dibsErr *core.Error
	if !errors.As(err, &dibsErr) || dibsErr.Code != "E_NO_MESSAGE" {
		t.Fatalf("recipient could acknowledge another agent's update: %v", err)
	}
	got := f.senderWakeOp(t, &core.Op{Kind: core.OpAckMessage, Token: f.sender, MsgSerial: id})
	if got["ok"] != true {
		t.Fatalf("sender could not acknowledge the orphaned update: %v", got)
	}
	f.requireQueuedUpdates(t, 0)
}

func senderWakeTestTurn() harnessenv.WakeTurn {
	now := time.Now().UTC()
	return harnessenv.WakeTurn{
		TurnActivity: harnessenv.TurnActivity{State: harnessenv.TurnInProgress, ObservedAt: now},
		ID:           "prior", StartedAt: now.Truncate(time.Minute).Add(-time.Hour),
	}
}

func (f *acceptedContactFixture) senderWakeOp(t *testing.T, op *core.Op) core.Result {
	t.Helper()
	got, err := f.e.Do(f.ctx, op)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (f *acceptedContactFixture) requireQueuedUpdates(t *testing.T, want int) {
	t.Helper()
	got, err := f.e.query(f.ctx, func() core.Result {
		return core.Result{"updates": f.e.pendingNotices("sender")}
	})
	if err != nil || strings.Count(fmt.Sprint(got["updates"]), "queued behind a running turn") != want {
		t.Fatalf("expected %d running-turn updates, got %v / %v", want, got, err)
	}
}

// Keep the former lock-regression exercise on the shared report projection.
// A new wake omits this routine report, while an explicit pull still reads it.
func TestWakeDigestOmitsMailboxPollAdviceKeptInExplicitPull(t *testing.T) {
	f := newAcceptedContactFixture(t)
	id, _ := f.send(t, core.MsgNotify, 1)
	ask, _ := f.send(t, core.MsgRequest, 2)
	watch := stopSenderWakeWatcher(t, f)
	turn := senderWakeTestTurn()
	turn.StartedAt = turn.ObservedAt.Add(-2 * time.Hour)
	if _, err := f.e.query(f.ctx, func() core.Result {
		r := watch.items[id]
		if r == nil {
			t.Error("setup: missing per-message receipt")
			return nil
		}
		r.retained = true
		r.queued = turn.ObservedAt.Add(-90 * time.Minute)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.e.observeSenderWake(f.ctx, "worker", watch, turn)
	f.requireQueuedUpdates(t, 1)
	checkpoint := f.senderWakeOp(t, &core.Op{
		Kind: core.OpAckBoard, Token: f.worker, MailboxPage: true, MailboxLimit: 1,
	})
	items, _ := checkpoint["inbox"].([]core.Result)
	if len(items) != 1 || items[0]["serial"] != ask {
		t.Fatalf("setup: checkpoint must leave the notify unread: %v", items)
	}
	checkWakeAndExplicitSenderReport(t, f, "next inbox poll (last poll ")
}

func TestWakeDigestOmitsToolWaitAdviceKeptInExplicitPull(t *testing.T) {
	now := time.Now().UTC()
	started, called := now.Add(-2*time.Hour), now.Add(-40*time.Minute)
	prior := wakeAppLifetimeProbe.Load()
	wakeAppLifetimeProbe.Store(func() harnessenv.WakeAppLifetime {
		return harnessenv.WakeAppLifetime{Known: true, StartedAt: started.Add(-time.Hour), ObservedAt: time.Now()}
	})
	t.Cleanup(func() { wakeAppLifetimeProbe.Store(prior) })
	f := newAcceptedContactFixture(t)
	f.send(t, core.MsgRequest, 1)
	writeOpenToolContactRollout(t, started, called, "running")
	turn := harnessenv.ReadWakeTurn(testcodexipc.Thread, time.Now())
	if !turn.OpenToolCallAt.Equal(called) {
		t.Fatalf("setup: unanswered call missing: %+v", turn)
	}
	waitOpenToolRollout(t, f, turn)
	f.requireQueuedUpdates(t, 1)
	checkWakeAndExplicitSenderReport(t, f, "its current tool call has been open since "+wakeTime(called))
}

func checkWakeAndExplicitSenderReport(t *testing.T, f *acceptedContactFixture, advice string) {
	t.Helper()
	const incoming = "new inbound test message"
	f.senderWakeOp(t, &core.Op{Kind: core.OpSendMessage, Token: f.worker, To: "sender", MsgType: core.MsgNotify, Body: incoming})
	done := make(chan [2]string, 1)
	go func() {
		_, _ = f.e.query(f.ctx, func() core.Result {
			f.e.wakers.mu.Lock()
			defer f.e.wakers.mu.Unlock()
			digest := f.e.socketNotice(f.e.state.Agents["sender"], "worker", core.MsgNotify)
			pull := strings.Join(f.e.pendingNotices("sender"), "\n")
			done <- [2]string{digest, pull}
			return nil
		})
	}()
	select {
	case got := <-done:
		if !strings.Contains(got[0], incoming) || strings.Contains(got[0], advice) || !strings.Contains(got[1], advice) {
			t.Fatalf("wake should carry new mail only; explicit view should retain %q: %q / %q", advice, got[0], got[1])
		}
	case <-time.After(5 * time.Second):
		t.Fatal("rendering the wake or reading its sender report under the wakers lock deadlocked the writer")
	}
}
