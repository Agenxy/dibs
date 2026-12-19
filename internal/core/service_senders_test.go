// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func serviceAdmissionFixture(t *testing.T) (*State, ServicePrincipal) {
	t.Helper()
	s := NewState("fixture", DefaultLimits())
	now := time.Unix(1, 0)
	mustApply(t, s, &Op{Kind: OpRegister, Name: "admin", NewToken: "admin-token"}, now)
	mustApply(t, s, &Op{Kind: OpGrantRole, To: "admin", Mode: RoleAdmin}, now)
	for _, id := range []string{"allowed", "outside"} {
		mustApply(t, s, &Op{Kind: OpRegister, Name: id, NewToken: id + "-token"}, now)
	}
	op := &Op{Kind: OpServiceAdd, Token: "admin-token", ServiceSender: &ServiceSender{
		ID: "service-job", Name: "job", Recipients: []string{"allowed"}, Verifier: strings.Repeat("a", 64),
	}}
	if err := s.Admit(op); err != nil {
		t.Fatalf("valid admin mint refused: %v", err)
	}
	mustApply(t, s, op, now)
	return s, ServicePrincipal{ID: "service-job", Generation: s.Serial}
}

func TestServiceSenderAdmitRestrictsActualIdentityAndPlainNotify(t *testing.T) {
	s, principal := serviceAdmissionFixture(t)
	valid := Op{Kind: OpServiceNotify, ServiceID: principal.ID, ServicePrincipal: principal,
		To: "allowed", MsgType: MsgNotify, Body: "fixture body"}
	if err := s.Admit(&valid); err != nil {
		t.Fatalf("allowed notify refused: %v", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*Op)
	}{
		{"wrong type", func(op *Op) { op.MsgType = MsgRequest }},
		{"outside recipient", func(op *Op) { op.To = "outside" }},
		{"role alias", func(op *Op) { op.To = "coordinator" }},
		{"substituted sender", func(op *Op) { op.ServiceID = "outside" }},
		{"agent token", func(op *Op) { op.Token = "admin-token" }},
		{"delegated grant", func(op *Op) { op.Grant = RoleAdmin }},
		{"request effect", func(op *Op) { op.Adopt = "outside" }},
		{"declaration", func(op *Op) { op.Kind = OpSetSlot }},
		{"unproved generation", func(op *Op) { op.ServicePrincipal.Generation++ }},
		{"absent principal", func(op *Op) { op.ServicePrincipal = ServicePrincipal{} }},
		{"empty body", func(op *Op) { op.Body = " " }},
		{"invalid priority", func(op *Op) { op.RequestPriority = "invented" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := valid
			tc.mutate(&op)
			before := s.Serial
			err := s.Admit(&op)
			var refused *Error
			if !errors.As(err, &refused) || refused.Hint == "" || s.Serial != before {
				t.Fatalf("scoped refusal must have guidance and change nothing: %v", err)
			}
		})
	}
}

func TestServiceSenderRevocationIsImmediateAndThereIsNoTimeExpiry(t *testing.T) {
	s, principal := serviceAdmissionFixture(t)
	// A recorded sweep a year later cannot silently revoke service authority.
	mustApply(t, s, &Op{Kind: OpSweep}, time.Unix(1, 0).Add(365*24*time.Hour))
	if err := s.ValidateServicePrincipal(principal); err != nil {
		t.Fatalf("until-revoked service silently expired: %v", err)
	}
	revoke := &Op{Kind: OpServiceRevoke, Token: "admin-token", ServiceID: principal.ID}
	if err := s.Admit(revoke); err != nil {
		t.Fatal(err)
	}
	mustApply(t, s, revoke, time.Unix(2, 0))
	op := &Op{Kind: OpServiceNotify, ServiceID: principal.ID, ServicePrincipal: principal,
		To: "allowed", MsgType: MsgNotify, Body: "must not append"}
	var refused *Error
	if err := s.Admit(op); !errors.As(err, &refused) || refused.Code != "E_SERVICE_CREDENTIAL" ||
		!strings.Contains(refused.Hint, "re-mint") {
		t.Fatalf("next send after revoke needs actionable refusal: %v", err)
	}
}
