// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func registerColdSeat(t *testing.T, s *State, name, session string) ClaudeColdSeat {
	t.Helper()
	res := mustApply(t, s, &Op{Kind: OpRegister, Name: name, SessionID: session, NewToken: name}, t0)
	id := res["agent_id"].(string)
	return ClaudeColdSeat{Agent: id, CreatedSerial: s.Agents[id].CreatedSerial, Session: session, AppSession: "local_" + session}
}

func TestClaudeColdContactFold(t *testing.T) {
	s := NewState("cold-claude", DefaultLimits())
	alpha := registerColdSeat(t, s, "alpha", "01a10520-0000-7000-8000-000000000001")
	beta := registerColdSeat(t, s, "beta", "01a10520-0000-7000-8000-000000000002")
	observe := func(at time.Time, seats ...ClaudeColdSeat) {
		t.Helper()
		op := &Op{Kind: OpClaudeColdObserved, ColdClaudeSince: at, ColdClaudeSeats: seats}
		if err := s.Admit(op); err != nil {
			t.Fatal(err)
		}
		mustApply(t, s, op, at)
	}
	observe(t0, alpha)
	first := s.Serial
	observe(t0.Add(time.Second), alpha)
	if s.Serial != first {
		t.Fatal("identical observations changed the ledger")
	}
	notice := &Op{Kind: OpClaudeColdNotified, ContactSerial: first}
	for range 2 {
		if err := s.Admit(notice); err != nil {
			t.Fatal(err)
		}
		mustApply(t, s, notice, t0)
	}
	observe(t0.Add(time.Minute), beta)
	c := s.ColdClaudeContact
	if c.Serial != first || !c.Since.Equal(t0) || !slices.Equal(c.Seats, []ClaudeColdSeat{beta}) ||
		!slices.Equal(c.Notices, []uint64{first + 1, first + 2}) {
		t.Fatalf("roster change lost the outage or its reminder budget: %+v", c)
	}
	if err := s.Admit(notice); err == nil {
		t.Fatal("a third notification passed admission")
	}
	before := s.Serial
	mustApply(t, s, notice, t0)
	if s.Serial != before {
		t.Fatal("fold added a third notice")
	}
	observe(t0.Add(time.Minute))
	if s.ColdClaudeContact != nil || s.Serial != before+1 {
		t.Fatal("an empty roster did not close the outage")
	}
	observe(t0.Add(time.Minute))
	if s.Serial != before+1 {
		t.Fatal("a repeated empty roster changed the ledger")
	}
	observe(t0.Add(2*time.Minute), beta)
	c = s.ColdClaudeContact
	if c.Serial <= first || !c.Since.Equal(t0.Add(2*time.Minute)) || len(c.Notices) != 0 {
		t.Fatalf("new outage inherited the old notice budget: %+v", c)
	}
}

func TestClaudeColdContactAdmitsOnlyCurrentBindings(t *testing.T) {
	s := NewState("cold-claude-admission", DefaultLimits())
	alpha := registerColdSeat(t, s, "alpha", "01a10520-0000-7000-8000-000000000001")
	beta := registerColdSeat(t, s, "beta", "01a10520-0000-7000-8000-000000000002")
	oldSession := alpha
	oldSession.Session = beta.Session
	oldIncarnation := alpha
	oldIncarnation.CreatedSerial++
	badLink := alpha
	badLink.AppSession = "https://example.invalid/"
	for _, tc := range []struct {
		name  string
		since time.Time
		seats []ClaudeColdSeat
	}{
		{"missing time", time.Time{}, []ClaudeColdSeat{alpha}},
		{"old session", t0, []ClaudeColdSeat{oldSession}},
		{"old incarnation", t0, []ClaudeColdSeat{oldIncarnation}},
		{"bad app session", t0, []ClaudeColdSeat{badLink}},
		{"duplicate seat", t0, []ClaudeColdSeat{alpha, alpha}},
		{"unsorted seats", t0, []ClaudeColdSeat{beta, alpha}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := &Op{Kind: OpClaudeColdObserved, ColdClaudeSince: tc.since, ColdClaudeSeats: tc.seats}
			if err := s.Admit(op); err == nil || !strings.Contains(err.Error(), "E_BAD_CONTACT") {
				t.Fatalf("invalid roster passed admission: %v", err)
			}
		})
	}
}

func TestClaudeColdAskNoticeAdmissionKeepsAMovingWatermark(t *testing.T) {
	s := NewState("cold-claude-asks", DefaultLimits())
	worker := registerColdSeat(t, s, "worker", "01a10520-0000-7000-8000-000000000001")
	ackReg(t, s, "sender", "sender", t0)
	observe := &Op{Kind: OpClaudeColdObserved, ColdClaudeSince: t0, ColdClaudeSeats: []ClaudeColdSeat{worker}}
	if err := s.Admit(observe); err != nil {
		t.Fatal(err)
	}
	mustApply(t, s, observe, t0)
	contact := s.ColdClaudeContact
	notice := &Op{Kind: OpClaudeColdNotified, ContactSerial: contact.Serial}
	for range 2 {
		if err := s.Admit(notice); err != nil {
			t.Fatal(err)
		}
		mustApply(t, s, notice, t0)
	}
	send := func(kind, to string) uint64 {
		t.Helper()
		return mustApply(t, s, &Op{Kind: OpSendMessage, Token: "sender", To: to, MsgType: kind, Body: "mail"}, t0)["msg_serial"].(uint64)
	}
	for _, serial := range []uint64{send(MsgNotify, worker.Agent), send(MsgQuestion, "sender")} {
		invalid := *notice
		invalid.MsgSerial = serial
		if err := s.Admit(&invalid); err == nil {
			t.Fatalf("ineligible source mail %d was admitted", serial)
		}
	}
	var oldestNotice uint64
	for i := range claudeColdReceiptLimit + 1 {
		op := *notice
		op.MsgSerial = send(MsgQuestion, worker.Agent)
		if err := s.Admit(&op); err != nil {
			t.Fatalf("new ask %d was capped: %v", i, err)
		}
		posted := mustApply(t, s, &op, t0)["notice_serial"].(uint64)
		if i == 0 {
			oldestNotice = posted
		}
		if !contact.IncludesNotice(posted) || contact.LastAskSerial != op.MsgSerial {
			t.Fatal("fold lost the posted receipt or the ask watermark")
		}
		if err := s.Admit(&op); err == nil {
			t.Fatal("the same ask could send a second notice")
		}
	}
	if len(contact.Notices) != 2 || len(contact.AskNotices) != claudeColdReceiptLimit || contact.IncludesNotice(oldestNotice) {
		t.Fatal("the ask receipt tail did not remain separate and bounded")
	}
}
