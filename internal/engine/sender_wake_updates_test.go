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
	count, err := f.e.query(f.ctx, func() core.Result {
		return core.Result{"updates": f.e.outstandingUpdateCount("sender")}
	})
	if err != nil || count["updates"] != 1 {
		t.Errorf("grouped messages counted as separate updates: %v / %v", count, err)
	}
	check(1)
	check(0)
	f.e.observeSenderWake(f.ctx, "worker", watch, turn)
	check(0)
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
