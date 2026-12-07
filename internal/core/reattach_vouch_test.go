// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"testing"
	"time"
)

func TestReattachAppliesOnlyAnAdmittedParentVoucher(t *testing.T) {
	for _, version := range []string{"historical", "admitted"} {
		t.Run(version, func(t *testing.T) { testReattachParentVoucher(t, version == "admitted") })
	}
}

func testReattachParentVoucher(t *testing.T, admit bool) {
	t.Helper()
	for _, mode := range []string{"live nonce", "dormant nonce", "session reattach"} {
		t.Run(mode, func(t *testing.T) {
			s := NewState("test", DefaultLimits())
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			fold := func(op *Op) Result {
				t.Helper()
				res, _, err := s.Apply(op, now)
				if err != nil {
					t.Fatal(err)
				}
				return res
			}
			const voucher = "fixture-historical-voucher"
			fold(&Op{Kind: OpRegister, Name: "hosting", NewToken: "parent-token"})
			child := &Op{Kind: OpRegister, Name: "worker", V7Semantics: true, NewToken: "child-token"}
			if mode == "session reattach" {
				child.SessionID = "fixture-session"
			} else {
				child.Nonce = "child-fixture-nonce"
				child.AgentKind = KindPersistent
			}
			fold(child)
			if mode == "dormant nonce" {
				fold(&Op{Kind: OpSweep, StaleAgents: []string{"worker"}})
			}
			fold(&Op{Kind: OpVouchChild, Token: "parent-token", Nonce: voucher})
			before := s.Serial
			reattach := *child
			reattach.Parent, reattach.ParentNonce, reattach.NewToken = "hosting", voucher, "reattach-token"
			if admit {
				if err := s.AdmitRegisterVouch(&reattach, now); err != nil {
					t.Fatal(err)
				}
				if reattach.ReattachParentCreated != s.Agents["hosting"].CreatedSerial || s.Serial != before {
					t.Fatal("admission must record provenance without advancing state")
				}
			}
			res := fold(&reattach)
			wantSerial, key := before+1, "reattached"
			if mode == "live nonce" {
				key = "resumed"
				if !admit {
					wantSerial = before
				}
			}
			if res[key] != true || s.Serial != wantSerial {
				t.Fatalf("registration result: %v, serial=%d want=%d", res, s.Serial, wantSerial)
			}
			row, issuer := s.Agents["worker"], s.Agents["hosting"]
			if !admit {
				if row.Parent != "" || row.ParentProven || !issuer.ChildNonces[voucher] {
					t.Fatal("historical reattachment applied the voucher")
				}
				return
			}
			if row.Parent != issuer.ID || !row.ParentProven || row.VouchedParentCreated != issuer.CreatedSerial ||
				issuer.ChildNonces[voucher] || s.OpenVouchedParent(row) != issuer {
				t.Fatal("fold lost the proof or left the voucher unspent")
			}
			if err := s.AdmitRegisterVouch(&reattach, now); err == nil {
				t.Fatal("a second admission accepted the consumed voucher")
			}
		})
	}
}

func TestReattachProofIdentifiesTheParentIncarnation(t *testing.T) {
	s := NewState("test", DefaultLimits())
	child := &Agent{ID: "worker", CreatedSerial: 1, Parent: "hosting", ParentProven: true, VouchedParentCreated: 3}
	parent := &Agent{ID: "hosting", CreatedSerial: 3}
	s.Agents[parent.ID], s.Agents[child.ID] = parent, child
	if !s.DescendsFrom(child.ID, parent.ID) || !parent.SameHands(child) {
		t.Fatal("vouched lineage did not grant its established coordination rights")
	}
	if got := s.OpenVouchedParent(child); got != parent {
		t.Fatalf("vouch from a later-born parent was lost: %v", got)
	}
	replacement := &Agent{ID: parent.ID, CreatedSerial: 9}
	s.Agents[parent.ID] = replacement
	if s.DescendsFrom(child.ID, parent.ID) || replacement.SameHands(child) {
		t.Fatal("vouched lineage was inherited by a different incarnation")
	}
	if got := s.OpenVouchedParent(child); got != nil {
		t.Fatalf("contact followed a replacement row: %v", got)
	}
}
