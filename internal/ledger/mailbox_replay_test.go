// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"reflect"
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

func TestMailboxRepairsReplayMixedHistoricalAndRecordedOps(t *testing.T) {
	led, _ := newLedger(t)
	lim := core.DefaultLimits()
	lim.MaxMailboxDepth = 2
	s := core.NewState("test", lim)
	write := func(op *core.Op) core.Result { return apply(t, s, led, op, t0) }
	for _, name := range []string{"sender", "reader"} {
		write(&core.Op{Kind: core.OpRegister, Name: name, NewToken: name, Nonce: name + "-nonce"})
	}
	for range 2 {
		id := write(&core.Op{Kind: core.OpSendMessage, Token: "sender", To: "reader", MsgType: core.MsgNotify, Body: "old fyi"})["msg_serial"].(uint64)
		write(&core.Op{Kind: core.OpActivityCheckpoint, Token: "reader", NotifyAnnounced: []uint64{id}})
	}
	// The old notify-only replacement still folds as written.
	write(&core.Op{Kind: core.OpSendMessage, Token: "sender", To: "reader", MsgType: core.MsgNotify, Body: "old replacement"})
	// Only new sends apply announced-FYI exemption and every-type replacement.
	var asks []uint64
	for range 2 {
		op := &core.Op{Kind: core.OpSendMessage, Token: "sender", To: "reader", MsgType: core.MsgRequest, Body: "new work", MailboxCapacity: true, QueueDebt: true}
		if err := s.Admit(op); err != nil {
			t.Fatal(err)
		}
		id := write(op)["msg_serial"].(uint64)
		asks = append(asks, id)
		write(&core.Op{Kind: core.OpRespond, Token: "reader", MsgSerial: id, Disposition: "queue", QueueDebt: true})
	}
	bulk := &core.Op{Kind: core.OpAckMessage, Token: "reader", NotifyThroughSerial: s.Serial}
	if err := s.Admit(bulk); err != nil {
		t.Fatal(err)
	}
	write(bulk)
	contact := &core.Op{Kind: core.OpContactEscalate, MsgSerial: asks[0], ContactMailboxFull: true}
	if err := s.Admit(contact); err != nil {
		t.Fatal(err)
	}
	write(contact)
	restored := core.NewState("test", lim)
	if _, err := led.Replay(restored); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s, restored) {
		t.Fatal("live/recorded mailbox state differs from encrypted cold replay")
	}
}

func TestUnreadBudgetReplayKeepsEarlierDisplacement(t *testing.T) {
	led, _ := newLedger(t)
	lim := core.DefaultLimits()
	lim.MaxMailboxDepth = 3
	s := core.NewState("test", lim)
	write := func(op *core.Op) core.Result { return apply(t, s, led, op, t0) }
	for _, name := range []string{"sender", "reader"} {
		write(&core.Op{Kind: core.OpRegister, Name: name, NewToken: name, Nonce: name + "-nonce"})
	}
	send := func(kind string, old bool) uint64 {
		t.Helper()
		op := &core.Op{
			Kind: core.OpSendMessage, Token: "sender", To: "reader", MsgType: kind,
			Body: "fixture", MailboxCapacity: true, MailboxUnreadOnly: !old,
		}
		if err := s.Admit(op); err != nil {
			t.Fatal(err)
		}
		return write(op)["msg_serial"].(uint64)
	}
	for range 2 {
		write(&core.Op{
			Kind: core.OpRespond, Token: "reader",
			MsgSerial: send(core.MsgRequest, true), Disposition: "queue", QueueDebt: true,
		})
	}
	before := send(core.MsgNotify, true)
	seen := send(core.MsgNotify, true)
	if s.Messages[before].State != core.MsgStateDisplaced || s.Messages[seen].State != core.MsgStatePending {
		t.Fatal("historical capacity did not displace at two accepted and one unread")
	}
	write(&core.Op{
		Kind: core.OpRequireV19Features, AgentID: "sender", RequiredFeatures: []string{core.FeatureUnreadMailbox},
	})
	send(core.MsgRequest, false)
	if s.Messages[seen].State != core.MsgStatePending {
		t.Fatal("split-budget send displaced an FYI despite two unused unread slots")
	}
	replayed := core.NewState("test", lim)
	if _, err := led.Replay(replayed); err != nil || !reflect.DeepEqual(s, replayed) {
		t.Fatalf("mixed history did not replay exactly: %v", err)
	}
}

func TestSupersedingFullMailboxUsesOneSendSerialOnColdReplay(t *testing.T) {
	led, _ := newLedger(t)
	limits := core.DefaultLimits()
	limits.MaxMailboxDepth = 2
	s := core.NewState("test", limits)
	write := func(op *core.Op) core.Result {
		t.Helper()
		if err := s.Admit(op); err != nil {
			t.Fatal(err)
		}
		return apply(t, s, led, op, t0)
	}
	for _, name := range []string{"sender", "reader"} {
		write(&core.Op{Kind: core.OpRegister, Name: name, NewToken: name, Nonce: name + "-nonce"})
	}
	var old []uint64
	for range 2 {
		old = append(old, write(&core.Op{
			Kind: core.OpSendMessage, Token: "sender", To: "reader", MsgType: core.MsgQuestion,
			Body: "earlier ask", MailboxCapacity: true,
		})["msg_serial"].(uint64))
	}
	write(&core.Op{
		Kind: core.OpRequireV19Features, RequiredFeatures: []string{core.FeatureSupersedingSend, core.FeatureUnreadMailbox},
	})
	before := s.Serial
	replacement := write(&core.Op{
		Kind: core.OpSendMessage, Token: "sender", To: "reader", MsgType: core.MsgRequest,
		Body: "replacement", MailboxCapacity: true, MailboxUnreadOnly: true, Supersedes: old,
	})["msg_serial"].(uint64)
	if replacement != before+1 || s.Serial != replacement {
		t.Fatalf("serial advanced from %d to %d with replacement at %d", before, s.Serial, replacement)
	}
	restored := core.NewState("test", limits)
	if _, err := led.Replay(restored); err != nil {
		t.Fatal(err)
	}
	for _, serial := range old {
		m := restored.Messages[serial]
		if m.State != core.MsgStateWithdrawn || m.RespondedAt != replacement || m.SupersededBy != replacement {
			t.Fatalf("cold replay did not withdraw ask %d at replacement %d: %+v", serial, replacement, m)
		}
	}
	if !reflect.DeepEqual(s, restored) {
		t.Fatal("cold replay disagrees with the atomic send")
	}
}
