// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"
)

func init() {
	checkMailIndex = func(s *State, cached *mailIndex) {
		if diff := mailIndexDiff(cached, rebuiltMailIndex(s)); diff != "" {
			panic("mail index trusted while stale: " + diff)
		}
	}
}

// sameState is replay equality: the recorded state, without the derived mail
// indexes, which reads may build on one side and not the other. Recipient
// membership survives ops but is still a rebuildable, unencoded derived view.
func sameState(a, b *State) bool {
	x, y := *a, *b
	x.mailIdx, y.mailIdx = nil, nil
	x.recipientIdx, y.recipientIdx = nil, nil
	return reflect.DeepEqual(&x, &y)
}

func rebuiltMailIndex(s *State) *mailIndex {
	x := &mailIndex{to: map[string][]*Message{}, from: map[string][]*Message{}}
	for _, serial := range sortedKeys(s.Messages) {
		m := s.Messages[serial]
		x.to[m.To] = append(x.to[m.To], m)
		x.from[m.From] = append(x.from[m.From], m)
	}
	return x
}

// The to side holds only the mailboxes asked for, so only those are compared.
// The from side is absent or whole.
func mailIndexDiff(got, want *mailIndex) string {
	for k := range got.to {
		if !slices.Equal(got.to[k], want.to[k]) {
			return fmt.Sprintf("to[%q]: cached %v, rebuilt %v", k, serials(got.to[k]), serials(want.to[k]))
		}
	}
	if got.from == nil {
		return ""
	}
	for _, m := range [][]string{sortedKeys(got.from), sortedKeys(want.from)} {
		for _, k := range m {
			if !slices.Equal(got.from[k], want.from[k]) {
				return fmt.Sprintf("from[%q]: cached %v, rebuilt %v", k, serials(got.from[k]), serials(want.from[k]))
			}
		}
	}
	return ""
}

func serials(ms []*Message) []uint64 {
	out := make([]uint64, len(ms))
	for i, m := range ms {
		out[i] = m.Serial
	}
	return out
}

// The invalidation rule itself, at the one place it can go wrong without the
// serial noticing: a change and a read inside the same op. Mail moved by a
// merge has to leave the source's index and arrive in the survivor's before
// the op that moved it finishes.
func TestMailIndexSeesAReaddressInsideOneOp(t *testing.T) {
	s := NewState("n1", DefaultLimits())
	now := time.Unix(1_700_000_000, 0)
	reg(t, s, "a", "ta", now)
	reg(t, s, "b", "tb", now)
	reg(t, s, "c", "tc", now)
	mustApply(t, s, &Op{Kind: OpSendMessage, Token: "ta", To: "b", MsgType: MsgNotify, Body: "one"}, now)
	if got := len(s.MailTo("b")); got != 1 {
		t.Fatalf("setup: b holds %d messages, want 1", got)
	}
	serial := s.Serial // unchanged across the move: this is the case the serial cannot see
	s.moveMail("b", "c")
	if s.Serial != serial {
		t.Fatalf("setup: moveMail advanced the serial, so this does not test the same-op case")
	}
	if got := len(s.MailTo("b")); got != 0 {
		t.Errorf("b still indexed with %d messages after its mail moved", got)
	}
	if got := len(s.MailTo("c")); got != 1 {
		t.Errorf("c indexed with %d messages after mail moved to it, want 1", got)
	}
}

// One reader's inbox costs that reader's mail, not the board's. check_in reads
// its own inbox, so every recorded check-in paid for sorting every mailbox at
// each start (issue 998). Allocations stand in for that work: they do not
// depend on the machine, and the old index made one group per mailbox.
func TestOneInboxReadDoesNotIndexOtherMailboxes(t *testing.T) {
	s := NewState("n1", DefaultLimits())
	for serial := uint64(1); serial <= 2000; serial++ {
		to := fmt.Sprintf("other-%d", serial%200)
		if serial%500 == 0 {
			to = "reader"
		}
		s.putMessage(&Message{Serial: serial, From: "sender", To: to, Type: MsgNotify, State: MsgStatePending})
	}
	if got := serials(s.MailTo("reader")); !slices.Equal(got, []uint64{500, 1000, 1500, 2000}) {
		t.Fatalf("setup: reader's mail is %v", got)
	}
	check := checkMailIndex
	candidates := checkCapacityCandidates
	checkMailIndex, checkCapacityCandidates = nil, nil
	t.Cleanup(func() { checkMailIndex, checkCapacityCandidates = check, candidates })
	allocs := testing.AllocsPerRun(20, func() {
		s.mailChanged()
		if len(s.MailTo("reader")) != 4 {
			t.Fatal("reader's mail changed")
		}
	})
	if allocs > 20 {
		t.Errorf("reading one mailbox after an op made %.0f allocations with 200 other mailboxes", allocs)
	}
}

// A message put into the map without the helpers is a bug the write guard
// refuses in this package. Fixtures elsewhere do it, so the count is checked.
func TestMailIndexNoticesAMessageAddedBehindItsBack(t *testing.T) {
	s := NewState("n1", DefaultLimits())
	s.putMessage(&Message{Serial: 1, From: "a", To: "b"})
	if len(s.MailTo("b")) != 1 {
		t.Fatal("setup: first message missing")
	}
	s.Messages[2] = &Message{Serial: 2, From: "a", To: "b"}
	if got := serials(s.MailTo("b")); !slices.Equal(got, []uint64{1, 2}) {
		t.Errorf("b's mail is %v, want [1 2]", got)
	}
}
