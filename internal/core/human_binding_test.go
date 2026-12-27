// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func humanBindingFixture(t *testing.T) (*State, Op) {
	t.Helper()
	s := NewState("operator-binding", DefaultLimits())
	person := regPersistent(t, s, "operator", "original-token", "human:original-account", t0)
	regPersistent(t, s, "worker", strings.Repeat("c", 64), "worker-nonce", t0)
	return s, Op{
		Kind: OpBindBoardHuman, HumanBindingOffline: true,
		HumanBinding: &HumanBinding{Row: person.ID, Created: person.CreatedSerial},
		MintedNonce:  "human:" + strings.Repeat("a", 64), NewToken: strings.Repeat("b", 64),
	}
}

func TestHumanBindingAdmissionRefusesIneligibleSelections(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*State, *Op)
	}{
		{"offline authorization required", func(_ *State, op *Op) { op.HumanBindingOffline = false }},
		{"explicit selection required", func(_ *State, op *Op) { op.HumanBinding = nil }},
		{"stale incarnation", func(_ *State, op *Op) { op.HumanBinding.Created++ }},
		{"missing row", func(_ *State, op *Op) { op.HumanBinding.Row = "missing" }},
		{"merged row", func(s *State, op *Op) { s.Agents[op.HumanBinding.Row].MergedInto = "worker" }},
		{"closed row", func(s *State, op *Op) { s.Agents[op.HumanBinding.Row].Status = StatusClosed }},
		{"ordinary row", func(s *State, op *Op) {
			op.HumanBinding.Row, op.HumanBinding.Created = "worker", s.Agents["worker"].CreatedSerial
		}},
		{"used nonce", func(s *State, op *Op) { s.Nonces[op.MintedNonce] = "worker" }},
		{"retired nonce", func(s *State, op *Op) {
			s.MergedNonces[op.MintedNonce] = MergedNonce{Rotated: true, From: "worker", Serial: s.Serial}
		}},
		{"used token", func(s *State, op *Op) { op.NewToken = s.Agents["worker"].Token }},
		{"ordinary nonce", func(_ *State, op *Op) { op.MintedNonce = strings.Repeat("a", 64) }},
		{"invalid nonce", func(_ *State, op *Op) { op.MintedNonce = "human:short" }},
		{"invalid token", func(_ *State, op *Op) { op.NewToken = "short" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, op := humanBindingFixture(t)
			tc.change(s, &op)
			before := s.Serial
			requireBindingError(t, s.Admit(&op), "E_HUMAN_BINDING")
			if s.Serial != before || s.HumanBinding != nil || s.AgentByToken("original-token") == nil {
				t.Fatal("refusal changed the board or its existing credential")
			}
		})
	}
}

func TestHumanBindingReplacesCredentialsAndPreservesMail(t *testing.T) {
	s, op := humanBindingFixture(t)
	person := s.Agents[op.HumanBinding.Row]
	oldNonce, oldToken := person.Nonce, person.Token
	ask := mustApply(t, s, &Op{
		Kind: OpSendMessage, Token: s.Agents["worker"].Token, To: person.ID,
		MsgType: MsgRequest, Body: "original open request",
	}, t0)["msg_serial"].(uint64)
	originalMessage := *s.Messages[ask]
	preview, err := s.PreviewHumanBinding(person.ID)
	if err != nil || preview["created_serial"] != person.CreatedSerial ||
		preview["messages"].(map[string]map[string]int)[MsgRequest][originalMessage.State] != 1 {
		t.Fatalf("preview did not identify the selected mailbox and its open request: %v, %v", preview, err)
	}
	s.Dedup["credential-fixture"] = &DedupRec{Agent: person.ID, Token: oldToken}
	s.Dedup["other-fixture"] = &DedupRec{Agent: "worker", Token: "unaffected"}
	if err := s.Admit(&op); err != nil {
		t.Fatal(err)
	}
	before := s.Serial
	mustApply(t, s, &op, t0)
	if s.Serial != before+1 || s.BoundHuman() != person || s.AgentByToken(op.NewToken) != person ||
		s.AgentByToken(oldToken) != nil || s.Nonces[oldNonce] != "" {
		t.Fatal("binding must advance one serial and replace the pair on the selected row")
	}
	requireBindingError(t, s.MergedNonceError(oldNonce), "E_NONCE_RETIRED")
	if s.Dedup["credential-fixture"] != nil || s.Dedup["other-fixture"] == nil {
		t.Fatal("binding must invalidate only the selected row's credential receipts")
	}
	got := s.Messages[ask]
	if got.To != originalMessage.To || got.Body != originalMessage.Body || got.State != originalMessage.State ||
		got.Terminal() || got.Serial != ask {
		t.Fatal("binding changed the original open request")
	}
	requireBindingError(t, s.Admit(&op), "E_HUMAN_BINDING")
}

func TestArchivedBoundHumanSurvivesGarbageCollection(t *testing.T) {
	s, op := humanBindingFixture(t)
	if err := s.Admit(&op); err != nil {
		t.Fatal(err)
	}
	mustApply(t, s, &op, t0)
	id := op.HumanBinding.Row
	dormant := t0.Add(s.Limits.AgentTTL + time.Minute)
	mustApply(t, s, &Op{Kind: OpSweep, StaleAgents: []string{id, "worker"}}, dormant)
	archived := dormant.Add(s.Limits.DormancyMax + time.Hour)
	mustApply(t, s, &Op{Kind: OpSweep}, archived)
	for _, id := range []string{id, "worker"} {
		if got := s.Agents[id]; got == nil || got.Status != StatusArchived {
			t.Fatalf("setup did not archive %q", id)
		}
	}
	mustApply(t, s, &Op{Kind: OpSweep, PurgeMail: true}, archived.Add(s.Limits.ArchiveRetention+time.Minute))
	if s.Agents["worker"] != nil || s.BoundHuman() != s.Agents[id] || s.Agents[id] == nil ||
		s.Agents[id].Nonce != "" || s.Nonces[op.MintedNonce] != id {
		t.Fatal("sweep failed to collect the ordinary archive while preserving the bound mailbox")
	}
}

func TestHumanBindingConflictCountsOpenDialogueOnTheOtherRow(t *testing.T) {
	s, op := humanBindingFixture(t)
	current := regPersistent(t, s, "current", "current-token", "human:current-account", t0)
	s.Messages[100] = &Message{Serial: 100, From: "worker", To: current.ID, Type: MsgQuestion, State: MsgStatePending}
	s.Messages[101] = &Message{Serial: 101, From: current.ID, To: "worker", Type: MsgRequest, State: MsgStateDelivered}
	s.Messages[102] = &Message{Serial: 102, From: "worker", To: current.ID, Type: MsgRequest, State: MsgStateDone}
	s.Messages[103] = &Message{Serial: 103, From: "worker", To: current.ID, Type: MsgNotify, State: MsgStatePending}
	if got := s.OpenHumanBindingConflict(op.HumanBinding.Row, current.ID); got != 2 {
		t.Fatalf("expected two open envelopes on the other row, got %d", got)
	}
	for _, account := range []string{"", op.HumanBinding.Row} {
		if got := s.OpenHumanBindingConflict(op.HumanBinding.Row, account); got != 0 {
			t.Fatalf("unexpected conflict without another row: %d", got)
		}
	}
}

func requireBindingError(t *testing.T, err error, code string) {
	t.Helper()
	var fault *Error
	if !errors.As(err, &fault) || fault.Code != code || fault.Hint == "" {
		t.Fatalf("expected %s with a corrective hint, got %v", code, err)
	}
}
