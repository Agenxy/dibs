// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"testing"
	"time"
)

func TestDerivedSendsKeepOuterRetentionPolicy(t *testing.T) {
	for _, kind := range []string{
		OpStallNotified, OpStalledWorkNotified, OpClaudeRelayNotified,
		OpFinishedWakeNotified, OpFinishedWakeBatchNotified, OpServiceNotify, OpLinkReceive,
	} {
		t.Run(kind, func(t *testing.T) {
			want, op := derivedRetentionFixture(t, kind, 3)
			mustApply(t, want, op, t0.Add(time.Second))
			legacy, op := derivedRetentionFixture(t, kind, 1)
			mustApply(t, legacy, op, t0.Add(time.Second))
			if retentionStateJSON(t, legacy) == retentionStateJSON(t, want) {
				t.Fatal("negative control: derived send was not sensitive to the legacy displacement limit")
			}
			got, op := derivedRetentionFixture(t, kind, 1)
			written := got.Limits
			written.MaxMailboxDepth = 3
			op.Retention = PlanRetentionInputs(op, written)
			if op.Retention == nil || op.Retention.MailboxCap == nil {
				t.Fatal("outer send omitted its input carrier")
			}
			mustApply(t, got, op, t0.Add(time.Second))
			if retentionStateJSON(t, got) != retentionStateJSON(t, want) {
				t.Fatal("inner send discarded the recorded outer displacement limit")
			}
		})
	}
}

func derivedRetentionFixture(t *testing.T, kind string, current int) (*State, *Op) {
	t.Helper()
	limits := DefaultLimits()
	limits.MaxMailboxDepth = 3
	s := NewState("derived-retention", limits)
	for _, name := range []string{"writer", "reader", "worker"} {
		ackReg(t, s, name, name, t0)
	}
	for range 2 {
		mustApply(t, s, &Op{Kind: OpSendMessage, Token: "writer", To: "reader", MsgType: MsgNotify, Body: "older FYI"}, t0)
	}
	source := mustApply(t, s, &Op{Kind: OpSendMessage, Token: "reader", To: "worker", MsgType: MsgRequest, Body: "source"}, t0)["msg_serial"].(uint64)
	op := &Op{
		Kind: kind, Token: "writer", To: "reader", MsgType: MsgNotify, Body: "notice",
		MsgSerial: source, MsgSerials: []uint64{source}, StalledWorker: "worker", DeclarationSerial: 1,
	}
	switch kind {
	case OpServiceNotify:
		op.ServiceID = "job"
		s.ServiceSenders = map[string]ServiceSender{"job": {
			ID: "job", Name: "job", Generation: 1,
			RecipientCreated: map[string]uint64{"reader": s.Agents["reader"].CreatedSerial},
		}}
	case OpLinkReceive:
		op.LinkID = "link"
		s.BoardLinks = map[string]BoardLink{"link": {ID: "link", Alias: "peer"}}
		op.LinkTransfer = &LinkTransfer{Sequence: 1, Origin: 1, From: "remote", To: "reader", Type: MsgNotify, Body: "notice"}
	}
	s.Limits.MaxMailboxDepth = current
	return s, op
}
