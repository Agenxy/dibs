// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The carrier enters over JSON deliberately: this test also compiles against
// the predecessor, which ignores the unknown field and fails behaviourally.
// Each case proves its own legacy sensitivity before asserting the new fold.
func TestRecordedNonDropInputsIgnoreCurrentLimits(t *testing.T) {
	for _, kind := range []string{
		"default", "active-ceiling", "persistent-ceiling", "deferred-default",
		"deferred-ceiling", "linked-receipt", "register-ttl",
	} {
		t.Run(kind, func(t *testing.T) {
			high, low := nonDropPolicies()
			oldHigh := runNonDropFold(t, kind, high, nil)
			oldLow := runNonDropFold(t, kind, low, nil)
			if reflect.DeepEqual(oldHigh, oldLow) {
				t.Fatal("negative control: the legacy fold was not sensitive to this input")
			}
			for _, written := range []Limits{high, low} {
				want := runNonDropFold(t, kind, written, nil)
				for _, current := range []Limits{high, low} {
					got := runNonDropFold(t, kind, current, &written)
					if !reflect.DeepEqual(want, got) {
						t.Errorf("recorded %s changed state/result/events under current policy\ngot %+v\nwant %+v", kind, got, want)
					}
				}
			}
		})
	}
}

// sleepingNote is a presentation boundary only if its policy changes the
// returned note and NOTHING in stored state or replay-produced events.
func TestArchivedRetentionExplanationIsReplyOnly(t *testing.T) {
	high, low := nonDropPolicies()
	a := runNonDropFold(t, "archived-note", high, nil)
	b := runNonDropFold(t, "archived-note", low, nil)
	if a.State != b.State || !reflect.DeepEqual(a.Events, b.Events) {
		t.Fatal("archival explanation reached state or events; it must be recorded")
	}
	an, aok := a.Result["note"].(string)
	bn, bok := b.Result["note"].(string)
	if !aok || !bok || an == bn || !strings.Contains(an, high.ArchiveRetention.String()) ||
		!strings.Contains(bn, low.ArchiveRetention.String()) {
		t.Fatal("setup: both current-policy archival explanations must be observable")
	}
	delete(a.Result, "note")
	delete(b.Result, "note")
	if !reflect.DeepEqual(a.Result, b.Result) {
		t.Fatal("archival presentation changed more than its reply note")
	}
}

func TestLinkedQuestionKeepsOuterFoldInputs(t *testing.T) {
	high, low := nonDropPolicies()
	var want nonDropOutcome
	for i, current := range []Limits{high, low} {
		s, op := derivedRetentionFixture(t, OpLinkReceive, 3)
		s.Limits = current
		op.LinkTransfer.Type = MsgQuestion
		if i != 0 {
			op.Fold = PlanFoldInputs(op, high)
			op.Retention = PlanRetentionInputs(op, high)
		}
		result, events, err := s.Apply(op, t0.Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		got := nonDropOutcome{retentionStateJSON(t, s), result, events}
		if i == 0 {
			want = got
		} else if !reflect.DeepEqual(want, got) {
			t.Fatal("inbound linked question discarded its outer response-window policy")
		}
	}
}

// Current adoptions move every readable/accepted record before consulting a
// capacity contact. Both legacy-full and unread-full contacts then see zero
// source debt under every positive policy; no new capacity input is needed.
func TestCompletedAdoptionCapacityIsEmptyBeforeThresholdComparison(t *testing.T) {
	for _, route := range []string{"direct", "approval"} {
		for _, unread := range []bool{false, true} {
			var want nonDropOutcome
			for i, cap := range []int{1, 8} {
				s, mail, request, contact := adoptionCapacityFixture(t, unread)
				op := &Op{
					Kind: OpAdoptAgent, Token: "token-lead", To: "lost", Space: "heir",
					AdoptAuthorised: true, V7Semantics: true, AdoptionRecovery: true,
				}
				if route == "approval" {
					op.Kind, op.MsgSerial, op.Disposition = OpRespond, request, "approve"
				}
				s.Limits.MaxMailboxDepth = cap
				if s.mailboxCounts("lost").Depth != 1 || s.legacyMailboxDepth("lost") != 1 {
					t.Fatal("setup: source must have real capacity debt before transfer")
				}
				result, events, err := s.Apply(op, t0.Add(time.Second))
				if err != nil || s.Messages[mail].To != "heir" || s.mailboxCounts("lost").Depth != 0 ||
					s.legacyMailboxDepth("lost") != 0 || s.Contacts[contact].ResolvedAt.IsZero() {
					t.Fatal("completed adoption retained capacity debt or an unresolved contact:", err)
				}
				got := nonDropOutcome{retentionStateJSON(t, s), result, events}
				if i == 0 {
					want = got
				} else if !reflect.DeepEqual(want, got) {
					t.Fatal("positive capacity affected completed adoption:", route, unread)
				}
			}
		}
	}
}

func adoptionCapacityFixture(t *testing.T, unread bool) (*State, uint64, uint64, uint64) {
	t.Helper()
	s := NewState("adoption-capacity", DefaultLimits())
	for _, id := range []string{"lost", "heir", "lead", "sender"} {
		ackReg(t, s, id, "token-"+id, t0)
	}
	mail := mustApply(t, s, &Op{Kind: OpSendMessage, Token: "token-sender", To: "lost", MsgType: MsgRequest, Body: "real unread work"}, t0)["msg_serial"].(uint64)
	request := mustApply(t, s, &Op{Kind: OpSendMessage, Token: "token-heir", To: "lead", MsgType: MsgRequest, Body: "recover", Adopt: "lost"}, t0)["msg_serial"].(uint64)
	mustApply(t, s, &Op{Kind: OpSweep, StaleAgents: []string{"lost"}}, t0)
	s.Limits.MaxMailboxDepth = 1
	op := &Op{Kind: OpContactEscalate, MsgSerial: mail, ContactMailboxFull: true}
	if unread {
		op = &Op{Kind: OpMailboxFullEpisode, MsgSerial: mail}
	}
	if err := s.Admit(op); err != nil {
		t.Fatal("setup: actual full-mailbox contact admission:", err)
	}
	contact := mustApply(t, s, op, t0)["contact_serial"].(uint64)
	if s.Contacts[contact] == nil || !s.Contacts[contact].MailboxFull {
		t.Fatal("setup: actual fold did not create a full-mailbox contact")
	}
	return s, mail, request, contact
}

type nonDropOutcome struct {
	State  string
	Result Result
	Events []Event
}

func nonDropPolicies() (Limits, Limits) {
	high := DefaultLimits()
	high.DefaultDeadline, high.MaxDeadline, high.MaxDeadlineDormant = 10*time.Minute, time.Hour, 48*time.Hour
	high.AgentTTL, high.ArchiveRetention, high.MaxMailboxDepth = 10*time.Minute, 7*24*time.Hour, 8
	low := high
	low.DefaultDeadline, low.MaxDeadline, low.MaxDeadlineDormant = time.Minute, 30*time.Minute, 24*time.Hour
	low.AgentTTL, low.ArchiveRetention, low.MaxMailboxDepth = time.Minute, 24*time.Hour, 1
	return high, low
}

func runNonDropFold(t *testing.T, kind string, current Limits, written *Limits) nonDropOutcome {
	t.Helper()
	s, op := nonDropFixture(t, kind)
	s.Limits = current
	if written != nil {
		op = wireNonDropInputs(t, op, *written)
	}
	result, events, err := s.Apply(op, t0.Add(5*time.Minute))
	if err != nil {
		t.Fatal("fixture fold:", kind, err)
	}
	if s.Limits != current {
		t.Fatal("fold changed immutable current admission configuration")
	}
	return nonDropOutcome{retentionStateJSON(t, s), result, events}
}

func nonDropFixture(t *testing.T, kind string) (*State, *Op) {
	t.Helper()
	if kind == "linked-receipt" {
		s, id, _ := linkedFixture(t)
		enterProject(t, s, &Op{
			Kind: OpLinkEnqueue, Token: "member", LinkID: id, To: "peer@beta",
			LinkTransfer: &LinkTransfer{To: "peer"}, MsgType: MsgQuestion, Body: "linked question",
		})
		head := s.BoardLinkMail[id].Pending[0]
		return s, &Op{Kind: OpLinkReceipt, LinkID: id, LinkedReceipt: &LinkReceipt{
			Sequence: head.Sequence, Serial: 99, Digest: head.digest(),
		}}
	}
	s := NewState("non-drop", DefaultLimits())
	ackReg(t, s, "writer", "writer", t0)
	if kind == "register-ttl" {
		regPersistent(t, s, "reader", "original", "held-nonce", t0)
		return s, &Op{Kind: OpRegister, Name: "reader", NewToken: "rotated", Nonce: "held-nonce", AgentKind: KindPersistent}
	}
	reader := ackReg(t, s, "reader", "reader", t0)
	op := &Op{Kind: OpSendMessage, Token: "writer", To: "reader", MsgType: MsgQuestion, Body: "question"}
	switch kind {
	case "default":
	case "active-ceiling":
		op.DeadlineSec = 1 << 30
	case "persistent-ceiling", "deferred-ceiling":
		reader.Kind = KindPersistent
		op.DeadlineSec = 1 << 30
		op.DeliveryStart = kind == "deferred-ceiling"
	case "deferred-default":
		op.DeliveryStart = true
	case "archived-note":
		reader.Status, reader.ArchivedAt = StatusArchived, t0
		op.MsgType = MsgNotify // the explanation is a result, not persisted mail
	default:
		t.Fatal("unknown fixture", kind)
	}
	return s, op
}

func wireNonDropInputs(t *testing.T, op *Op, limits Limits) *Op {
	t.Helper()
	raw, err := json.Marshal(op)
	if err != nil {
		t.Fatal(err)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	carrier := map[string]any{
		"send": map[string]any{
			"default_deadline_ns": limits.DefaultDeadline, "max_deadline_ns": limits.MaxDeadline,
			"persistent_deadline_ns": limits.MaxDeadlineDormant,
		},
		"linked_deadline_ns": limits.MaxDeadlineDormant,
		"register_ttl_ns":    limits.AgentTTL,
	}
	envelope["fold_inputs"], err = json.Marshal(carrier)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Op
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	decoded.Token = op.Token // transport-only authentication is not on the wire
	return &decoded
}
