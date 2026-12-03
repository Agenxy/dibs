// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"errors"
	"testing"
)

func TestSupersedingSendClearsQueueDebtAtItsOwnSerial(t *testing.T) {
	f := newQueueFoldFixture(t)
	queued := f.queue("high", t0)
	remaining := f.queue("low", t0)
	question := f.apply(Op{
		Kind: OpSendMessage, Token: "t-lead", To: "worker", MsgType: MsgQuestion, Body: "earlier ask",
	})["msg_serial"].(uint64)
	handoff := f.apply(Op{
		Kind: OpSendMessage, Token: "t-lead", To: "worker", MsgType: MsgHandoff, Body: "handoff",
	})["msg_serial"].(uint64)
	op := Op{
		Kind: OpSendMessage, Token: "t-lead", To: "worker", MsgType: MsgRequest, Body: "replacement",
		MailboxCapacity: true, MailboxUnreadOnly: true, Supersedes: []uint64{queued, question}, OpID: "replacement",
	}
	for _, bad := range []struct {
		token string
		ids   []uint64
		code  string
	}{
		{"t-lead", []uint64{queued, queued}, "E_BAD_ARG"},
		{"t-lead", []uint64{queued, handoff}, "E_BAD_DISPOSITION"},
		{"t-worker", []uint64{queued, question}, "E_NOT_SENDER"},
	} {
		refused := op
		refused.Token, refused.Supersedes = bad.token, bad.ids
		var e *Error
		if err := f.s.Admit(&refused); !errors.As(err, &e) || e.Code != bad.code {
			t.Fatalf("Admit %v as %s = %v, want %s", bad.ids, bad.token, err, bad.code)
		}
		f.order(queued, remaining)
	}
	if err := f.s.Admit(&op); err != nil {
		t.Fatal(err)
	}
	before := f.s.Serial
	replacement := f.apply(op)["msg_serial"].(uint64)
	if replacement != before+1 || f.s.Serial != replacement {
		t.Fatalf("serial before=%d replacement=%d final=%d", before, replacement, f.s.Serial)
	}
	for _, id := range op.Supersedes {
		m := f.s.Messages[id]
		if m.State != MsgStateWithdrawn || m.QueueDebt || m.RespondedAt != replacement || m.SupersededBy != replacement {
			t.Fatalf("old ask %d did not withdraw with its replacement: %+v", id, m)
		}
	}
	f.order(remaining)
	if err := f.s.Admit(&op); err != nil {
		t.Fatal("retry failed after original asks withdrew:", err)
	}
	if r := f.apply(op); r["deduplicated"] != true || r["msg_serial"] != replacement || f.s.Serial != replacement {
		t.Fatalf("retry changed the send: %v", r)
	}
	f.replay()
}

func TestMailboxEpisodeReplacesLegacyCapacityContactAndKeepsReachability(t *testing.T) {
	limits := DefaultLimits()
	limits.MaxMailboxDepth = 2
	s := NewState("mailbox", limits)
	for _, id := range []string{"sender", "reader", "coordinator"} {
		ackReg(t, s, id, id, t0)
	}
	mustApply(t, s, &Op{Kind: OpGrantRole, To: "coordinator", Mode: RoleCoordinator}, t0)
	send := func() uint64 {
		return mustApply(t, s, &Op{
			Kind: OpSendMessage, Token: "sender", To: "reader", MsgType: MsgQuestion, Body: "source",
		}, t0)["msg_serial"].(uint64)
	}
	first := send()
	op := Op{Kind: OpMailboxFullEpisode, MsgSerial: first, To: "coordinator"}
	if err := s.Admit(&op); err == nil {
		t.Fatal("capacity contact admitted with an available slot")
	}
	second := send()
	ordinary := mustApply(t, s, &Op{Kind: OpContactEscalate, MsgSerial: first}, t0)["contact_serial"].(uint64)
	legacy := mustApply(t, s, &Op{
		Kind: OpContactEscalate, MsgSerial: second, ContactMailboxFull: true,
	}, t0)["contact_serial"].(uint64)
	wrongRoute := op
	wrongRoute.To = "sender"
	if err := s.Admit(&wrongRoute); err == nil {
		t.Fatal("capacity contact admitted with a non-coordinator route")
	}
	if err := s.Admit(&op); err != nil {
		t.Fatal(err)
	}
	result, events, err := s.Apply(&op, t0)
	if err != nil || len(events) != 3 || events[0].To != "reader" || events[1].To != "coordinator" ||
		events[2].Type != "contact.resolved" {
		t.Fatalf("record/mail routes: %v %v %v", result, events, err)
	}
	episode := result["contact_serial"].(uint64)
	if open := s.OpenMailboxFullEpisode("reader"); open == nil || open.Serial != episode {
		t.Fatalf("no open capacity episode: %v", open)
	}
	if s.Contacts[legacy].ResolvedAt.IsZero() || !s.Contacts[ordinary].ResolvedAt.IsZero() ||
		s.Messages[first].ContactEscalatedAt != ordinary {
		t.Fatal("capacity episode did not replace only the legacy capacity contact")
	}
	if r, evs, err := s.Apply(&op, t0); err != nil || r["deduplicated"] != true ||
		r["contact_serial"] != episode || len(evs) != 0 || s.Serial != episode {
		t.Fatalf("repeat created another episode: %v %v %v", r, evs, err)
	}
}
