// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"bytes"
	"encoding/gob"
	"fmt"
	"maps"
	"testing"
	"time"
)

func init() {
	checkCapacityCandidates = func(s *State, agent string, cached map[uint64]*Message) {
		want := map[uint64]*Message{}
		for serial, m := range s.Messages {
			if m.To == agent {
				want[serial] = m
			}
		}
		if !maps.Equal(cached, want) {
			panic(fmt.Sprintf("recipient mail index trusted while stale for %q: cached %d rebuilt %d", agent, len(cached), len(want)))
		}
	}
}

// Enter through the real historical/admission decision, not an index getter.
// A recipient query must not visit another recipient's retained messages.
func TestCapacityScanSkipsUnrelatedRecipients(t *testing.T) {
	s := NewState("recipient-scan", DefaultLimits())
	for i := uint64(1); i <= 1300; i++ {
		to := "unrelated"
		if i <= 10 {
			to = "reader"
		}
		s.Messages[i] = &Message{Serial: i, To: to, From: "sender", Type: MsgNotify, State: MsgStatePending}
	}
	previous := checkCapacityCandidates
	t.Cleanup(func() { checkCapacityCandidates = previous })
	calls, visited := 0, 0
	checkCapacityCandidates = func(_ *State, agent string, candidates map[uint64]*Message) {
		calls++
		if agent != "reader" {
			t.Fatalf("wrong decision recipient %q", agent)
		}
		visited += len(candidates)
	}
	op := &Op{To: "reader", MsgType: MsgNotify, MailboxUnreadOnly: true}
	want, wantRefused := frozenCapacityDisplacement(s, op, 10)
	got, refused := s.capacityDisplacementWithLimit(op, 10)
	if got != want || refused != wantRefused {
		t.Fatal("recipient scan changed the frozen capacity decision")
	}
	if calls != 1 || visited != 10 {
		t.Fatalf("capacity decision visited %d candidates in %d calls; want exactly 10 recipient messages, not the 1300-message board", visited, calls)
	}
}

func assertRecipientBuckets(t *testing.T, s *State, extra ...string) {
	t.Helper()
	recipients := map[string]bool{}
	for _, m := range s.Messages {
		recipients[m.To] = true
	}
	for _, id := range extra {
		recipients[id] = true
	}
	for id := range recipients {
		want := map[uint64]*Message{}
		for serial, m := range s.Messages {
			if m.To == id {
				want[serial] = m
			}
		}
		if !maps.Equal(s.capacityCandidates(id), want) {
			t.Fatalf("recipient bucket differs from fresh rebuild for %q", id)
		}
	}
}

func TestRecipientCacheSurvivesUnrelatedOperations(t *testing.T) {
	s := NewState("recipient-cache", DefaultLimits())
	reg(t, s, "sender", "ts", t0)
	reg(t, s, "reader", "tr", t0)
	mustApply(t, s, &Op{Kind: OpSendMessage, Token: "ts", To: "reader", MsgType: MsgNotify, Body: "one"}, t0)
	first := fmt.Sprintf("%p", s.capacityCandidates("reader"))
	mustApply(t, s, &Op{Kind: OpAckBoard, Token: "ts"}, t0.Add(time.Second))
	if next := fmt.Sprintf("%p", s.capacityCandidates("reader")); next != first {
		t.Fatal("recipient index was rebuilt after an unrelated operation")
	}
	mustApply(t, s, &Op{Kind: OpSendMessage, Token: "ts", To: "reader", MsgType: MsgNotify, Body: "second"}, t0.Add(2*time.Second))
	if len(s.Messages) != 2 {
		t.Fatal("setup: second production send did not add a message")
	}
	assertRecipientBuckets(t, s)
}

func TestRecipientCacheTracksEveryAddressRewrite(t *testing.T) {
	for _, route := range []string{"legacy-adoption", "legacy-merge", "supported-adoption-merge"} {
		t.Run(route, func(t *testing.T) {
			s := NewState("recipient-move", DefaultLimits())
			from := reg(t, s, "source", "ts", t0)
			into := reg(t, s, "heir", "th", t0)
			reg(t, s, "sender", "tp", t0)
			serial := mustApply(t, s, &Op{Kind: OpSendMessage, Token: "tp", To: from.ID, MsgType: MsgQuestion, Body: "move me"}, t0)["msg_serial"].(uint64)
			assertRecipientBuckets(t, s, from.ID, into.ID)
			switch route {
			case "legacy-adoption":
				s.readdressMail(from, into, false)
			case "legacy-merge":
				s.moveMail(from.ID, into.ID)
			default:
				s.moveOwnedMailRecord(s.Messages[serial], from.ID, into.ID)
			}
			if s.Messages[serial].To != into.ID {
				t.Fatal("setup: production mail move did not happen")
			}
			assertRecipientBuckets(t, s, from.ID, into.ID)
		})
	}
}

func TestRecipientCacheTracksEverySweepDeletion(t *testing.T) {
	for _, route := range []string{"consumed", "retention", "purge"} {
		t.Run(route, func(t *testing.T) {
			s := NewState("recipient-sweep", DefaultLimits())
			s.Limits.TerminalRetention = 1
			for serial := uint64(1); serial <= 2; serial++ {
				s.Messages[serial] = &Message{
					Serial: serial, From: "sender", To: "reader", Type: MsgNotify,
					State: MsgStateDisplaced, TerminalAt: t0.Add(-2 * time.Hour), Consumed: route == "consumed",
				}
			}
			if route == "purge" {
				s.Agents["reader"] = &Agent{ID: "reader", Status: StatusArchived, ArchivedAt: t0.Add(-365 * 24 * time.Hour)}
				for _, m := range s.Messages {
					m.State, m.TerminalAt = MsgStatePending, time.Time{}
				}
			}
			assertRecipientBuckets(t, s, "reader")
			mustApply(t, s, &Op{Kind: OpSweep, PurgeMail: true}, t0)
			if len(s.Messages) >= 2 {
				t.Fatal("setup: sweep did not delete any messages")
			}
			assertRecipientBuckets(t, s, "reader")
		})
	}
}

func TestRecipientCacheTracksBoardLinkAndSnapshotReload(t *testing.T) {
	s, id, _ := linkedFixture(t)
	assertRecipientBuckets(t, s, "manager@beta")
	enterProject(t, s, &Op{
		Kind: OpLinkEnqueue, Token: "member", LinkID: id, To: "manager@beta",
		LinkTransfer: &LinkTransfer{To: "manager"}, MsgType: MsgNotify, Body: "first",
	})
	assertRecipientBuckets(t, s, "manager@beta")
	var encoded bytes.Buffer
	if err := gob.NewEncoder(&encoded).Encode(s); err != nil {
		t.Fatal(err)
	}
	var restored State
	if err := gob.NewDecoder(&encoded).Decode(&restored); err != nil {
		t.Fatal(err)
	}
	assertRecipientBuckets(t, &restored, "manager@beta")
	enterProject(t, &restored, &Op{
		Kind: OpLinkEnqueue, Token: "member", LinkID: id, To: "manager@beta",
		LinkTransfer: &LinkTransfer{To: "manager"}, MsgType: MsgNotify, Body: "after snapshot",
	})
	if len(restored.Messages) != 2 {
		t.Fatal("snapshot continuation did not retain both linked messages")
	}
	assertRecipientBuckets(t, &restored, "manager@beta")
}
