// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"bytes"
	"encoding/gob"
	"math/rand/v2"
	"reflect"
	"testing"
)

// Compare the complete snapshot-persisted graph, including credentials whose
// json:"-" tags deliberately omit them from ordinary JSON. Derived caches are
// not snapshot state and must not make the old/new query appear different.
func capacitySnapshot(t *testing.T, s *State) *State {
	t.Helper()
	var data bytes.Buffer
	if err := gob.NewEncoder(&data).Encode(s); err != nil {
		t.Fatal(err)
	}
	var copy State
	if err := gob.NewDecoder(&data).Decode(&copy); err != nil {
		t.Fatal(err)
	}
	return &copy
}

func frozenCapacityMail(s *State, m *Message, agent string) bool {
	return m.To == agent && (m.Serial >= s.mailFloor(agent) || s.adoptedFor(m, agent))
}

func frozenUnreadMailboxMail(s *State, m *Message, agent string) bool {
	if m == nil || m.Terminal() || !frozenCapacityMail(s, m, agent) {
		return false
	}
	if m.Type == MsgNotify {
		return !m.FYIPresented()
	}
	at := max(m.AdoptedAt, 1)
	return m.DeliveredAt < at && m.AckedAt < at
}

// Frozen before #998's optimization. Keep the slow sorted-index route here:
// sharing the optimized depth/displacement helper would hide its regressions.
func frozenCapacityDisplacement(s *State, op *Op, limit int) (*Message, bool) {
	depth := 0
	for _, m := range s.MailTo(op.To) {
		if !op.MailboxUnreadOnly {
			if m.To == op.To && (m.acceptedQueueDebt() ||
				(frozenCapacityMail(s, m, op.To) && !m.Terminal() && !m.FYIPresented())) {
				depth++
			}
		} else if frozenUnreadMailboxMail(s, m, op.To) {
			depth++
		}
	}
	if op.MailboxUnreadOnly {
		for _, serial := range op.Supersedes {
			if frozenUnreadMailboxMail(s, s.Messages[serial], op.To) {
				depth--
			}
		}
	}
	full := depth >= limit
	var oldest *Message
	fyis := 0
	for _, m := range s.Messages {
		if !frozenCapacityMail(s, m, op.To) || m.Type != MsgNotify ||
			(m.State != MsgStatePending && m.State != MsgStateDelivered) {
			continue
		}
		fyis++
		if full && m.FYIPresented() {
			continue
		}
		if oldest == nil || m.Serial < oldest.Serial {
			oldest = m
		}
	}
	if full {
		return oldest, oldest == nil
	}
	if op.MsgType == MsgNotify && fyis >= limit {
		return oldest, false
	}
	return nil, false
}

func TestCapacityDisplacementMatchesFrozenOracle(t *testing.T) {
	rng := rand.New(rand.NewPCG(998, 835770))
	types := []string{MsgNotify, MsgQuestion, MsgRequest, MsgHandoff}
	states := []string{
		MsgStatePending, MsgStateDelivered, MsgStateAcked, MsgStateApproved,
		MsgStateQueued, MsgStateAnswered, MsgStateDone, MsgStateDenied, MsgStateDisplaced,
		MsgStateWithdrawn, MsgStateExpiredSilent,
	}
	limits := []int{-1, 0, 1, 2, 8, 32, 256}
	for scenario := range 120 {
		s := NewState("scan", DefaultLimits())
		s.Serial = 1000
		for _, id := range []string{"recipient", "other"} {
			s.Agents[id] = &Agent{
				ID: id, Status: StatusActive,
				CreatedSerial: rng.Uint64N(200), TruncatedBefore: rng.Uint64N(400),
			}
		}
		for i := uint64(1); i <= 500; i++ {
			to := "recipient"
			if rng.IntN(3) != 0 {
				to = "other"
			}
			m := &Message{
				Serial: i, To: to, From: "sender", Body: "synthetic",
				Type: types[rng.IntN(len(types))], State: states[rng.IntN(len(states))],
				QueueDebt: rng.IntN(2) == 0, Consumed: rng.IntN(4) == 0,
			}
			if rng.IntN(2) == 0 {
				m.DeliveredAt = rng.Uint64N(600)
			}
			if rng.IntN(2) == 0 {
				m.AckedAt = rng.Uint64N(600)
			}
			if rng.IntN(2) == 0 {
				m.NotifyAnnouncedAt = rng.Uint64N(600)
			}
			if rng.IntN(3) == 0 {
				m.AdoptedFrom, m.AdoptedAt = "previous", rng.Uint64N(600)
			}
			s.Messages[i] = m
		}
		// One graph comparison per scenario covers all its queries: a query that
		// changed state would still differ here. Copying it per query took over
		// five minutes under riscv64 emulation.
		before := capacitySnapshot(t, s)
		for trial := range 12 {
			op := &Op{To: "recipient", MsgType: types[rng.IntN(len(types))], MailboxUnreadOnly: trial%2 == 0}
			if trial%3 == 0 {
				op.To = "other"
			}
			if trial%5 == 0 {
				op.To = "missing"
			}
			op.Supersedes = []uint64{rng.Uint64N(501), rng.Uint64N(501), 9999}
			op.Supersedes = append(op.Supersedes, op.Supersedes[0]) // duplicates are historical decisions
			limit := limits[rng.IntN(len(limits))]
			want, wantRefused := frozenCapacityDisplacement(s, op, limit)
			got, gotRefused := s.capacityDisplacementWithLimit(op, limit)
			if got != want || gotRefused != wantRefused {
				t.Fatalf("scenario%d trial%d limit%d unread%t: got(%v,%t), want(%v,%t)",
					scenario, trial, limit, op.MailboxUnreadOnly, got, gotRefused, want, wantRefused)
			}
		}
		if !reflect.DeepEqual(before, capacitySnapshot(t, s)) {
			t.Fatalf("scenario%d: capacity query changed persistent state", scenario)
		}
	}
}

func TestCapacityDisplacementKeepsLegacyDebtAndDuplicateSupersedes(t *testing.T) {
	s := NewState("scan", DefaultLimits())
	s.Agents["reader"] = &Agent{ID: "reader", TruncatedBefore: 100}
	s.Messages[1] = &Message{Serial: 1, To: "reader", Type: MsgRequest, State: MsgStateApproved, QueueDebt: true}
	if m, refused := s.capacityDisplacementWithLimit(&Op{To: "reader"}, 1); m != nil || !refused {
		t.Fatal("legacy accepted debt below watermark stopped counting")
	}
	s.Agents["reader"].TruncatedBefore = 0
	s.Messages[1] = &Message{Serial: 1, To: "reader", Type: MsgRequest, State: MsgStatePending}
	s.Messages[2] = &Message{Serial: 2, To: "reader", Type: MsgRequest, State: MsgStatePending}
	op := &Op{To: "reader", MsgType: MsgRequest, MailboxUnreadOnly: true, Supersedes: []uint64{1, 1}}
	if m, refused := s.capacityDisplacementWithLimit(op, 1); m != nil || refused {
		t.Fatal("per-occurrence historical supersedes deduction was normalized")
	}
}

func TestSendAdmissionDoesNotBuildSortedMailIndex(t *testing.T) {
	s := NewState("scan", DefaultLimits())
	reg(t, s, "sender", "ts", t0)
	reg(t, s, "reader", "tr", t0)
	for i := uint64(1); i <= 100; i++ {
		s.Messages[i] = &Message{Serial: i, To: "reader", From: "sender", Type: MsgNotify, State: MsgStatePending}
	}
	s.mailChanged()
	err := s.Admit(&Op{
		Kind: OpSendMessage, Token: "ts", To: "reader", MsgType: MsgNotify,
		Body: "synthetic admission", MailboxCapacity: true, MailboxUnreadOnly: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.mailIdx != nil {
		t.Fatal("one send admission rebuilt the entire sorted mail index")
	}
}
