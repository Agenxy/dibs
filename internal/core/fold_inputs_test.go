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
