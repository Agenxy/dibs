// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"testing"
	"time"
)

func TestAntigravityApprovalContactFoldPreservesIndependentCause(t *testing.T) {
	s := antigravityApprovalBoard(t)
	first := sendApprovalMail(t, s)
	alert := applyApprovalOp(t, s, approvalContactOp(first, 747), t0)["contact_serial"].(uint64)
	posted := t0.Add(time.Minute)
	applyApprovalOp(t, s, Op{Kind: OpContactNotified, ContactSerial: alert}, posted)
	second := sendApprovalMail(t, s)
	if r := applyApprovalOp(t, s, approvalContactOp(second, 747), posted.Add(time.Hour)); r["contact_serial"] != alert {
		t.Fatalf("same step changed episode: %v", r)
	}
	c := s.Contacts[alert]
	if c.Count != 2 || c.OldestSerial != first || c.HighWater != second || !c.NotifiedAt.Equal(posted) {
		t.Fatalf("join changed the posting receipt or lost the source: %+v", c)
	}
	before := s.Serial
	if r := applyApprovalOp(t, s, approvalContactOp(second, 747), posted.Add(time.Hour)); r["deduplicated"] != true || s.Serial != before || c.Count != 2 {
		t.Fatalf("duplicate source mutated the fold: %v", r)
	}

	third := sendApprovalMail(t, s)
	other := applyApprovalOp(t, s, Op{Kind: OpContactEscalate, MsgSerial: third}, posted)["contact_serial"].(uint64)
	if other == alert || s.Contacts[other].Reason != "" || s.Contacts[other].Approval != nil {
		t.Fatal("the approval absorbed an independent contact cause")
	}
	reminderAt := posted.Add(AntigravityApprovalReminder)
	reminder := applyApprovalOp(t, s, approvalContactOp(second, 747), reminderAt)["contact_serial"].(uint64)
	if reminder == alert || !c.ResolvedAt.Equal(reminderAt) || s.Messages[second].ContactEscalatedAt != reminder {
		t.Fatal("the confirmed old approval did not rotate its reminder")
	}
}

func TestAntigravityApprovalContactReadAndClearingAffectDifferentState(t *testing.T) {
	s := antigravityApprovalBoard(t)
	first := sendApprovalMail(t, s)
	alert := applyApprovalOp(t, s, approvalContactOp(first, 0), t0)["contact_serial"].(uint64)
	posted := t0.Add(time.Minute)
	applyApprovalOp(t, s, Op{Kind: OpContactNotified, ContactSerial: alert}, posted)
	applyApprovalOp(t, s, Op{Kind: OpMarkDelivered, MsgSerials: []uint64{first}}, posted)
	applyApprovalOp(t, s, Op{Kind: OpContactResolved, ContactSerial: alert}, posted)
	second := sendApprovalMail(t, s)
	if r := applyApprovalOp(t, s, approvalContactOp(second, 0), posted.Add(time.Minute)); r["contact_serial"] != alert {
		t.Fatalf("reading mail re-armed a still-waiting approval: %v", r)
	}
	if c := s.Contacts[alert]; !c.ResolvedAt.IsZero() || c.Count != 1 || c.OldestSerial != second {
		t.Fatalf("the reopened summary did not start with new unread mail: %+v", c)
	}
	cleared := posted.Add(2 * time.Minute)
	clearOp := Op{Kind: OpAntigravityApprovalCleared, ContactSerial: alert}
	applyApprovalOp(t, s, clearOp, cleared)
	before := s.Serial
	applyApprovalOp(t, s, clearOp, cleared)
	if c := s.Contacts[alert]; s.Serial != before || !c.Approval.ClearedAt.Equal(cleared) || !c.ResolvedAt.Equal(cleared) {
		t.Fatalf("approval clearing did not resolve just once: %+v", c)
	}
	if r := applyApprovalOp(t, s, approvalContactOp(second, 0), cleared.Add(time.Minute)); r["contact_serial"] == alert {
		t.Fatalf("a positively cleared step did not re-arm: %v", r)
	}
}

func TestAntigravityApprovalHistoryOutlivesPruningAndAllowsANewBinding(t *testing.T) {
	s := antigravityApprovalBoard(t)
	contact := func(mail uint64, at time.Time) Result {
		t.Helper()
		op := approvalContactOp(mail, 747)
		op.ContactOnce = true
		return applyApprovalOp(t, s, op, at)
	}
	first := sendApprovalMail(t, s)
	initial := contact(first, t0)["contact_serial"].(uint64)
	posted := t0.Add(time.Minute)
	applyApprovalOp(t, s, Op{Kind: OpContactNotified, ContactSerial: initial}, posted)
	afterRetention := posted.Add(8 * 24 * time.Hour)
	mustApply(t, s, &Op{Kind: OpSweep}, afterRetention)
	if s.Contacts[initial] != nil {
		t.Fatal("setup: old contact still exists")
	}
	next := sendApprovalMail(t, s)
	before := s.Serial
	if r := contact(next, afterRetention); r["deduplicated"] != true || s.Serial != before ||
		!s.Messages[next].UnconsumedEnvelope() {
		t.Fatalf("the pruned step alerted again or consumed the new mail: %v", r)
	}
	applyApprovalOp(t, s, Op{Kind: OpAntigravityBinding, Token: "worker-token"}, afterRetention)
	applyApprovalOp(t, s, Op{
		Kind: OpAntigravityBinding, Token: "worker-token", SessionID: approvalCoreSession,
	}, afterRetention)
	if r := contact(next, afterRetention); r["deduplicated"] == true || r["contact_serial"] == initial {
		t.Fatalf("the new binding inherited the old approval alert: %v", r)
	}
}

func TestAntigravityApprovalContactRefusesAnUnboundSource(t *testing.T) {
	s := antigravityApprovalBoard(t)
	op := approvalContactOp(sendApprovalMail(t, s), 747)
	for _, bad := range []Op{
		{Kind: op.Kind, SessionID: op.SessionID},
		{Kind: op.Kind, SessionID: "other", MsgSerial: op.MsgSerial},
		{Kind: OpAntigravityApprovalCleared, ContactSerial: op.MsgSerial},
	} {
		if err := s.Admit(&bad); err == nil {
			t.Fatalf("admitted an invalid approval operation: %+v", bad)
		}
	}
}

const approvalCoreSession = "01a10520-0000-7000-8000-000000000097"

func antigravityApprovalBoard(t *testing.T) *State {
	t.Helper()
	s := NewState("approval", DefaultLimits())
	ackReg(t, s, "sender", "sender-token", t0)
	applyApprovalOp(t, s, Op{
		Kind: OpRegister, Name: "worker", NewToken: "worker-token", Nonce: "worker-nonce",
		AgentKind: KindPersistent, SessionID: approvalCoreSession,
	}, t0)
	applyApprovalOp(t, s, Op{Kind: OpAckBoard, Token: "worker-token"}, t0)
	applyApprovalOp(t, s, Op{Kind: OpAntigravityBinding, Token: "worker-token", SessionID: approvalCoreSession}, t0)
	return s
}

func sendApprovalMail(t *testing.T, s *State) uint64 {
	t.Helper()
	return applyApprovalOp(t, s, Op{
		Kind: OpSendMessage, Token: "sender-token", To: "worker", MsgType: MsgRequest, Body: "request",
	}, t0)["msg_serial"].(uint64)
}

func approvalContactOp(serial, step uint64) Op {
	return Op{Kind: OpAntigravityApprovalContact, MsgSerial: serial, SessionID: approvalCoreSession, AntigravityStep: step}
}

func applyApprovalOp(t *testing.T, s *State, op Op, at time.Time) Result {
	t.Helper()
	if err := s.Admit(&op); err != nil {
		t.Fatalf("admit %s: %v", op.Kind, err)
	}
	return mustApply(t, s, &op, at)
}
