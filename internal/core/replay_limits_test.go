// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"encoding/json"
	"testing"
)

// The identical operation must be refused as NEW work and accepted as recorded
// history. Never replace this with a test that merely counts admission calls.
func TestLowerLimitsRejectIngressButStillFoldHistory(t *testing.T) {
	for _, tc := range []struct {
		name string
		op   Op
		low  func(*Limits)
	}{
		{"register-name", Op{Kind: OpRegister, Name: "new-worker", NewToken: "new-token"}, func(l *Limits) { l.MaxNameBytes = 1 }},
		{"register-description", Op{Kind: OpRegister, Name: "new-worker", Description: "description", NewToken: "new-token"}, func(l *Limits) { l.MaxDescBytes = 1 }},
		{"register-nonce", Op{Kind: OpRegister, Name: "new-worker", Nonce: "new-nonce", NewToken: "new-token"}, func(l *Limits) { l.MaxIDBytes = 1 }},
		{"slot-body", Op{Kind: OpSetSlot, Text: "long text"}, func(l *Limits) { l.MaxBodyBytes = 1 }},
		{"slot-dirs", Op{Kind: OpSetSlot, Dirs: []string{"/one", "/two"}}, func(l *Limits) { l.MaxDirs = 1 }},
		{"slot-refs", Op{Kind: OpSetSlot, Refs: []string{"issue:1", "issue:2"}}, func(l *Limits) { l.MaxDirs = 1 }},
		{"send-body", Op{Kind: OpSendMessage, To: "reader", MsgType: MsgRequest, Body: "long text"}, func(l *Limits) { l.MaxBodyBytes = 1 }},
		{"send-id", Op{Kind: OpSendMessage, To: "reader", MsgType: MsgNotify, Body: "text", OpID: "long-id"}, func(l *Limits) { l.MaxIDBytes = 1 }},
		{"answer-body", Op{Kind: OpRespond, Disposition: "answer", Body: "long answer"}, func(l *Limits) { l.MaxBodyBytes = 1 }},
		{"done-body", Op{Kind: OpRespond, Disposition: "done", Body: "long delivery"}, func(l *Limits) { l.MaxBodyBytes = 1 }},
		{"progress-body", Op{Kind: OpRespond, Disposition: "progress", Body: "long progress"}, func(l *Limits) { l.MaxBodyBytes = 1 }},
		{"review-body", Op{Kind: OpRespond, Disposition: "flag", Body: "long review"}, func(l *Limits) { l.MaxBodyBytes = 1 }},
		{"open-topic", Op{Kind: OpSpaceOpen, Space: "new-space", Text: "long topic"}, func(l *Limits) { l.MaxBodyBytes = 1 }},
		{"post-body", Op{Kind: OpSpacePost, Space: "work", Body: "long post"}, func(l *Limits) { l.MaxBodyBytes = 1 }},
		{"announcement-body", Op{Kind: OpSpaceAnnounce, Space: "work", Body: "long announcement"}, func(l *Limits) { l.MaxBodyBytes = 1 }},
		{"claim-path", Op{Kind: OpClaim, Path: "/new", Mode: ClaimShared}, func(l *Limits) { l.MaxPathBytes = 1 }},
		{"claim-note", Op{Kind: OpClaim, Path: "/new", Mode: ClaimShared, Note: "long note"}, func(l *Limits) { l.MaxNoteBytes = 1 }},
		{"voucher-nonce", Op{Kind: OpVouchChild, Nonce: "long-nonce"}, func(l *Limits) { l.MaxIDBytes = 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewState("limit-history", DefaultLimits())
			ackReg(t, s, "actor", "actor", t0)
			ackReg(t, s, "reader", "reader", t0)
			mustApply(t, s, &Op{Kind: OpSpaceOpen, Token: "actor", Space: "work", Text: "topic"}, t0)
			question := mustApply(t, s, &Op{Kind: OpSendMessage, Token: "reader", To: "actor", MsgType: MsgQuestion, Body: "question"}, t0)["msg_serial"].(uint64)
			request := mustApply(t, s, &Op{Kind: OpSendMessage, Token: "reader", To: "actor", MsgType: MsgRequest, Body: "request"}, t0)["msg_serial"].(uint64)
			mustApply(t, s, &Op{Kind: OpRespond, Token: "actor", MsgSerial: request, Disposition: "approve"}, t0)
			op := tc.op
			op.Token = "actor"
			if op.Kind == OpRespond {
				op.MsgSerial = request
				if op.Disposition == "answer" {
					op.MsgSerial = question
				}
				if op.Disposition == "flag" {
					op.Token = "reader"
				}
			}
			if err := s.Admit(&op); err != nil {
				t.Fatalf("setup: high-limit admission failed: %v", err)
			}
			tc.low(&s.Limits)
			before, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Admit(&op); err == nil {
				t.Error("lowered limit no longer constrains NEW ingress")
			}
			after, err := json.Marshal(s)
			if err != nil || string(before) != string(after) {
				t.Fatal("refused ingress changed replayable state", err)
			}
			serial := s.Serial
			if _, _, err := s.Apply(&op, t0); err != nil {
				t.Fatalf("historical operation refused under lower limit: %v", err)
			}
			if s.Serial != serial+1 {
				t.Fatal("historical operation did not fold exactly once")
			}
		})
	}
}

func TestLowerCountLimitsPreserveHistoryAndRenewals(t *testing.T) {
	for _, kind := range []string{"agents", "persistent", "spaces", "slots", "claims-agent", "claims-global", "mailbox", "queue"} {
		t.Run(kind, func(t *testing.T) {
			s := NewState("limit-counts", DefaultLimits())
			for _, id := range []string{"actor", "reader"} {
				regPersistent(t, s, id, id, "nonce-"+id, t0)
				mustApply(t, s, &Op{Kind: OpAckBoard, Token: id}, t0)
			}
			op := Op{Token: "actor"}
			switch kind {
			case "agents", "persistent":
				op = Op{Kind: OpRegister, Name: "third", AgentKind: KindPersistent, Nonce: "third-nonce", NewToken: "third-token"}
				if kind == "agents" {
					s.Limits.MaxAgents = 1
				} else {
					s.Limits.MaxPersistentAgents = 1
				}
			case "spaces":
				for _, id := range []string{"one", "two"} {
					mustApply(t, s, &Op{Kind: OpSpaceOpen, Token: "actor", Space: id, Text: "topic"}, t0)
				}
				s.Limits.MaxAgents = 1
				op.Kind, op.Space, op.Text = OpSpaceOpen, "three", "topic"
			case "slots":
				for _, id := range []string{"s1", "s2"} {
					mustApply(t, s, &Op{Kind: OpSetSlot, Token: "actor", SlotID: id, Text: "work"}, t0)
				}
				s.Limits.MaxSlotsPerAgent = 1
				if err := s.Admit(&Op{Kind: OpSetSlot, Token: "actor", SlotID: "s1", Text: "updated"}); err != nil {
					t.Fatal("lower cap blocked an existing slot update", err)
				}
				op.Kind, op.Text = OpSetSlot, "new work"
			case "claims-agent", "claims-global":
				for _, path := range []string{"/one", "/two"} {
					mustApply(t, s, &Op{Kind: OpClaim, Token: "actor", Path: path, Mode: ClaimShared}, t0)
				}
				if kind == "claims-agent" {
					s.Limits.MaxClaimsPerAgent = 1
				} else {
					s.Limits.MaxClaimsGlobal = 1
				}
				if err := s.Admit(&Op{Kind: OpClaim, Token: "actor", Path: "/one", Mode: ClaimShared}); err != nil {
					t.Fatal("lower cap blocked claim renewal", err)
				}
				op.Kind, op.Path, op.Mode = OpClaim, "/three", ClaimShared
			case "mailbox":
				for range 2 {
					mustApply(t, s, &Op{Kind: OpSendMessage, Token: "actor", To: "reader", MsgType: MsgRequest, Body: "accepted history"}, t0)
				}
				s.Limits.MaxMailboxDepth = 1
				op.Kind, op.To, op.MsgType, op.Body = OpSendMessage, "reader", MsgRequest, "historical third"
			case "queue":
				var first uint64
				for i := range 3 {
					id := mustApply(t, s, &Op{Kind: OpSendMessage, Token: "reader", To: "actor", MsgType: MsgRequest, Body: "work", QueueDebt: true}, t0)["msg_serial"].(uint64)
					if i < 2 {
						mustApply(t, s, &Op{Kind: OpRespond, Token: "actor", MsgSerial: id, Disposition: "queue", QueueDebt: true}, t0)
						first = id
					} else {
						op.Kind, op.MsgSerial, op.Disposition, op.QueueDebt = OpRespond, id, "queue", true
					}
				}
				s.Limits.MaxMailboxDepth = 1
				if err := s.Admit(&Op{Kind: OpRespond, Token: "actor", MsgSerial: first, Disposition: "queue", QueueDebt: true}); err != nil {
					t.Fatal("lower cap blocked an already-queued retry", err)
				}
			}
			serial := s.Serial
			if err := s.Admit(&op); err == nil || s.Serial != serial {
				t.Error("lower cap did not reject a new operation without changing serial", err)
			}
			if _, _, err := s.Apply(&op, t0); err != nil {
				t.Fatal("lower cap refused historical operation", err)
			}
			if s.Serial != serial+1 {
				t.Fatal("historical operation did not advance exactly once")
			}
		})
	}
}
