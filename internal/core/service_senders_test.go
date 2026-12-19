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
		RecipientCreated: map[string]uint64{"allowed": s.Agents["allowed"].CreatedSerial},
	}}
	if err := s.Admit(op); err != nil {
		t.Fatalf("valid admin mint refused: %v", err)
	}
	mustApply(t, s, op, now)
	return s, ServicePrincipal{ID: "service-job", Generation: s.Serial}
}

func TestServiceSenderAdmitRestrictsActualIdentityAndPlainNotify(t *testing.T) {
	s, principal := serviceAdmissionFixture(t)
	valid := Op{
		Kind: OpServiceNotify, ServiceID: principal.ID, ServicePrincipal: principal,
		To: "allowed", MsgType: MsgNotify, Body: "fixture body",
	}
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
	op := &Op{
		Kind: OpServiceNotify, ServiceID: principal.ID, ServicePrincipal: principal,
		To: "allowed", MsgType: MsgNotify, Body: "must not append",
	}
	var refused *Error
	if err := s.Admit(op); !errors.As(err, &refused) || refused.Code != "E_SERVICE_CREDENTIAL" ||
		!strings.Contains(refused.Hint, "re-mint") {
		t.Fatalf("next send after revoke needs actionable refusal: %v", err)
	}
}

func TestServiceSenderGrantDoesNotFollowPurgedRecipientID(t *testing.T) {
	s, principal := serviceAdmissionFixture(t)
	created := s.Agents["allowed"].CreatedSerial
	now := time.Unix(10, 0)
	mustApply(t, s, &Op{Kind: OpSweep, StaleAgents: []string{"allowed"}}, now)
	now = now.Add(s.Limits.StaleGrace + time.Second)
	mustApply(t, s, &Op{Kind: OpSweep}, now)
	if s.Agents["allowed"].Status != StatusArchived {
		t.Fatal("setup: recipient was not archived through its recorded lifecycle")
	}
	now = now.Add(s.Limits.ArchiveRetention + time.Second)
	mustApply(t, s, &Op{Kind: OpSweep}, now)
	if s.Agents["allowed"] != nil {
		t.Fatal("setup: recipient was not actually purged")
	}
	registered := mustApply(t, s, &Op{Kind: OpRegister, Name: "allowed", NewToken: "replacement-token"}, now)
	if registered["agent_id"] != "allowed" || s.Agents["allowed"].CreatedSerial == created {
		t.Fatal("setup: allocator did not reuse the ID for a distinct incarnation")
	}
	op := &Op{
		Kind: OpServiceNotify, ServiceID: principal.ID, ServicePrincipal: principal,
		To: "allowed", MsgType: MsgNotify, Body: "must not reach replacement",
	}
	before := s.Serial
	var refused *Error
	if err := s.Admit(op); !errors.As(err, &refused) || refused.Code != "E_SERVICE_RECIPIENT_CHANGED" ||
		!strings.Contains(refused.Hint, "incarnation changed") || !strings.Contains(refused.Hint, "re-mint") || s.Serial != before {
		t.Fatalf("grant followed a purged ID to its replacement: %v", err)
	}
}

func TestServiceSenderRetryCannotCrossRemintedGrant(t *testing.T) {
	s, principal := serviceAdmissionFixture(t)
	op := Op{
		Kind: OpServiceNotify, ServiceID: principal.ID, ServicePrincipal: principal,
		To: "allowed", MsgType: MsgNotify, Body: "same payload", OpID: "producer-event",
	}
	first := mustApply(t, s, &op, time.Unix(2, 0))
	before := s.Serial
	retry := mustApply(t, s, &op, time.Unix(3, 0))
	if retry["deduplicated"] != true || retry["msg_serial"] != first["msg_serial"] || s.Serial != before {
		t.Fatal("same-grant retry changed its receipt or appended")
	}
	mustApply(t, s, &Op{Kind: OpServiceRevoke, ServiceID: principal.ID}, time.Unix(4, 0))
	prior := s.ServiceSenders[principal.ID]
	prior.Generation, prior.LastSendSerial, prior.LastSendAt = 0, 0, time.Time{}
	prior.Verifier = strings.Repeat("b", 64)
	mint := &Op{Kind: OpServiceAdd, Token: "admin-token", ServiceID: principal.ID, ServiceSender: &prior}
	if err := s.Admit(mint); err != nil {
		t.Fatal(err)
	}
	mustApply(t, s, mint, time.Unix(5, 0))
	op.ServicePrincipal.Generation = s.ServiceSenders[principal.ID].Generation
	op.Attachments = nil // applySend normalizes an absent list in its recorded op.
	if err := s.Admit(&op); err != nil {
		t.Fatal(err)
	}
	before = s.Serial
	_, _, err := s.Apply(&op, time.Unix(6, 0))
	var refused *Error
	if !errors.As(err, &refused) || refused.Code != "E_OP_ID_CONFLICT" ||
		!strings.Contains(refused.Hint, "fresh op_id") || s.Serial != before {
		t.Fatalf("re-minted grant returned the previous grant's receipt: %v", err)
	}
	op.OpID = "fresh-event"
	fresh := mustApply(t, s, &op, time.Unix(7, 0))
	if fresh["msg_serial"] == first["msg_serial"] {
		t.Fatal("fresh event did not deliver")
	}
}

func TestServiceSenderAddressesCannotBeTakenByAnAgent(t *testing.T) {
	for _, name := range []string{"job", "service-job", "service_job"} {
		t.Run(name, func(t *testing.T) {
			s, _ := serviceAdmissionFixture(t)
			op := &Op{Kind: OpRegister, Name: name, NewToken: "new-agent"}
			var refused *Error
			if err := s.Admit(op); !errors.As(err, &refused) || refused.Hint == "" {
				t.Fatalf("ordinary registration can take a service name/ID: %v", err)
			}
		})
	}
}

func TestServiceSenderMintCannotTakeAnAgentName(t *testing.T) {
	s, _ := serviceAdmissionFixture(t)
	prior := s.ServiceSenders["service-job"]
	prior.ID, prior.Name, prior.Generation = "service-other", "allowed", 0
	prior.Verifier = strings.Repeat("b", 64)
	var refused *Error
	if err := s.Admit(&Op{Kind: OpServiceAdd, Token: "admin-token", ServiceSender: &prior}); !errors.As(err, &refused) || refused.Hint == "" {
		t.Fatalf("service mint can take an ordinary agent's name: %v", err)
	}
}

func TestServiceSenderRevokedIdentityCanBeRemintedOnlyAsItself(t *testing.T) {
	s, old := serviceAdmissionFixture(t)
	mustApply(t, s, &Op{Kind: OpServiceRevoke, ServiceID: old.ID}, time.Unix(3, 0))
	prior := s.ServiceSenders[old.ID]
	prior.Generation, prior.Verifier = 0, strings.Repeat("b", 64)
	op := &Op{Kind: OpServiceAdd, Token: "admin-token", ServiceID: old.ID, ServiceSender: &prior}
	if err := s.Admit(op); err != nil {
		t.Fatalf("revoked service's own identity cannot be explicitly re-minted: %v", err)
	}
	mustApply(t, s, op, time.Unix(4, 0))
	if s.ValidateServicePrincipal(old) == nil || s.ServiceSenders[old.ID].Generation == old.Generation {
		t.Fatal("re-mint retained the old grant")
	}
	prior.ID, prior.Generation, prior.Verifier = "service-impostor", 0, strings.Repeat("c", 64)
	if err := s.Admit(&Op{Kind: OpServiceAdd, Token: "admin-token", ServiceSender: &prior}); err == nil {
		t.Fatal("a different service can take the reserved name")
	}
}

func TestServiceSenderReservationsKeepHistoricalCollisionFolds(t *testing.T) {
	s, principal := serviceAdmissionFixture(t)
	// A historical accepted registration is folded without today's admission.
	op := &Op{Kind: OpRegister, Name: "job", NewToken: "historical-token"}
	if err := s.Admit(op); err == nil {
		t.Fatal("new ingress must reject the display-name collision")
	}
	result, _, err := s.Apply(op, time.Unix(3, 0))
	if err != nil || result["agent_id"] != "job" || s.Agents["job"] == nil ||
		s.ServiceSenders[principal.ID].Name != "job" {
		t.Fatalf("historical collision no longer folds: %v", err)
	}
	// Revocation does not release either address to a different kind.
	mustApply(t, s, &Op{Kind: OpServiceRevoke, ServiceID: principal.ID}, time.Unix(4, 0))
	for _, name := range []string{"job", principal.ID} {
		if err := s.Admit(&Op{Kind: OpRegister, Name: name, NewToken: "new-token"}); err == nil {
			t.Fatal("revocation released a service reservation")
		}
	}
}

func TestServiceSenderAddressRulesDoNotBanPrefixes(t *testing.T) {
	s, _ := serviceAdmissionFixture(t)
	if err := s.Admit(&Op{Kind: OpRegister, Name: "service-unrelated", NewToken: "new-token"}); err != nil {
		t.Fatalf("unreserved ordinary name was banned by prefix: %v", err)
	}
	prior := s.ServiceSenders["service-job"]
	prior.ID, prior.Name, prior.Generation = "different-id", "different-label", 0
	prior.Verifier = strings.Repeat("b", 64)
	if err := s.Admit(&Op{Kind: OpServiceAdd, Token: "admin-token", ServiceSender: &prior}); err != nil {
		t.Fatalf("unreserved service identity was banned by prefix: %v", err)
	}
}

func TestServiceSenderReservationsCoverCrossMapAndRecoveryEffects(t *testing.T) {
	for _, tc := range []struct {
		name string
		op   Op
	}{
		{"service id versus label", Op{Kind: OpServiceAdd, Token: "admin-token", ServiceSender: &ServiceSender{ID: "job", Name: "other-label", Recipients: []string{"allowed"}, Verifier: strings.Repeat("c", 64)}}},
		{"service label versus id", Op{Kind: OpServiceAdd, Token: "admin-token", ServiceSender: &ServiceSender{ID: "other-id", Name: "service-job", Recipients: []string{"allowed"}, Verifier: strings.Repeat("c", 64)}}},
		{"recover registration", Op{Kind: OpRegister, Name: "fresh", RecoverFrom: "service-job", NewToken: "fresh-token"}},
		{"adoption survivor", Op{Kind: OpAdoptAgent, Token: "admin-token", To: "allowed", Space: "service-job"}},
		{"adoption request", Op{Kind: OpSendMessage, Token: "admin-token", To: "allowed", MsgType: MsgRequest, Body: "request", Adopt: "service-job"}},
		{"merge request", Op{Kind: OpSendMessage, Token: "admin-token", To: "allowed", MsgType: MsgRequest, Body: "request", Merge: &MergeRequest{From: "service-job", Into: "allowed", Fence: "sha256:" + strings.Repeat("a", 64)}}},
		{"direct merge", Op{Kind: OpMergeAgents, To: "allowed", MergeInto: "service-job"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := serviceAdmissionFixture(t)
			op := tc.op
			if op.ServiceSender != nil {
				op.ServiceSender.RecipientCreated = map[string]uint64{"allowed": s.Agents["allowed"].CreatedSerial}
			}
			var domain *Error
			if err := s.Admit(&op); !errors.As(err, &domain) || domain.Code != "E_SERVICE_ADDRESS" {
				t.Fatalf("reserved identity did not refuse at admission: %v", err)
			}
		})
	}
}

func TestServiceSenderReservationAlsoFencesNonceOnlyResumeAfterHistoricalCollision(t *testing.T) {
	s, _ := serviceAdmissionFixture(t)
	res := mustApply(t, s, &Op{Kind: OpRegister, Name: "job", Nonce: "historical-job", NewToken: "historical-token"}, time.Unix(3, 0))
	if res["agent_id"] != "job" || s.Nonces["historical-job"] != "job" {
		t.Fatal("setup did not fold the historical collision")
	}
	var domain *Error
	if err := s.Admit(&Op{Kind: OpResume, Nonce: "historical-job", ResumeID: "historical-resume", NewToken: "new-token"}); !errors.As(err, &domain) || domain.Code != "E_SERVICE_ADDRESS" {
		t.Fatalf("nonce-only resume captured a reserved service address: %v", err)
	}
}

func TestServiceRemintAdmissionCannotCreateAnUnknownIdentity(t *testing.T) {
	s, _ := serviceAdmissionFixture(t)
	c := s.ServiceSenders["service-job"]
	c.ID, c.Name, c.Generation, c.Verifier = "missing-service", "new-label", 0, strings.Repeat("b", 64)
	before := s.Serial
	var domain *Error
	if err := s.Admit(&Op{Kind: OpServiceAdd, Token: "admin-token", ServiceID: c.ID, ServiceSender: &c}); !errors.As(err, &domain) || domain.Code != "E_SERVICE_REFERENCE" || s.Serial != before {
		t.Fatalf("remint created or admitted an unknown identity: %v", err)
	}
}
