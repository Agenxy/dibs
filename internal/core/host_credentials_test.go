// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestHostCredentialAgentAdmission(t *testing.T) {
	s := NewState("hub", DefaultLimits())
	s.Agents["caller"] = &Agent{ID: "caller", Token: "fixture-token", Role: RoleMember}
	for _, role := range []string{RoleMember, RoleCoordinator, RoleAdmin} {
		s.Agents["caller"].Role = role
		op := Op{Kind: OpHostCredentialAdd, Token: "fixture-token", HostCredential: &HostCredential{HostID: "remote", Label: "Desk", Verifier: strings.Repeat("a", 64)}}
		want := "E_NOT_ADMIN"
		if role == RoleAdmin {
			want = ""
		}
		requireHostAdmission(t, s, &op, want)
	}
}

func TestHostCredentialAdmissionAndReissue(t *testing.T) {
	s := NewState("hub", DefaultLimits())
	now := time.Unix(2, 0)
	add := func(host, label, verifier string) Op {
		return Op{
			Kind: OpHostCredentialAdd, HostAdmin: true,
			HostCredential: &HostCredential{HostID: host, Label: label, Verifier: verifier},
		}
	}
	digest := strings.Repeat("a", 64)
	first := add("worker-host", "Desk", digest)
	for _, tc := range []struct {
		label string
		op    Op
		code  string
	}{
		{"no admin authority", Op{Kind: OpHostCredentialAdd, HostCredential: first.HostCredential}, "E_NOT_PERMITTED"},
		{"missing enrollment record", Op{Kind: OpHostCredentialAdd, HostAdmin: true}, "E_HOST_ID"},
		{"invalid host ID", add(" some host ", "Desk", digest), "E_HOST_ID"},
		{"local host", add("hub", "Desk", digest), "E_HOST_ID"},
		{"blank label", add("worker-host", "", digest), "E_HOST_ID"},
		{"malformed verifier", add("worker-host", "Desk", "malformed"), "E_HOST_CREDENTIAL"},
		{
			"revoke before issue",
			Op{Kind: OpHostCredentialRevoke, HostAdmin: true, HostCredential: first.HostCredential},
			"E_HOST_CREDENTIAL",
		},
	} {
		t.Run(tc.label, func(t *testing.T) { requireHostAdmission(t, s, &tc.op, tc.code) })
	}
	requireHostAdmission(t, s, &first, "")
	mustApply(t, s, &first, now)
	issued := HostPrincipal{HostID: "worker-host", Generation: s.Serial}
	duplicate := add("worker-host", "Desk", strings.Repeat("b", 64))
	requireHostAdmission(t, s, &duplicate, "E_HOST_CREDENTIAL")
	reused := add("another-host", "Laptop", digest)
	requireHostAdmission(t, s, &reused, "E_HOST_CREDENTIAL")

	revoke := Op{Kind: OpHostCredentialRevoke, HostAdmin: true, HostCredential: &HostCredential{HostID: issued.HostID}}
	requireHostAdmission(t, s, &revoke, "")
	mustApply(t, s, &revoke, now)
	requireHostAdmission(t, s, &revoke, "E_HOST_CREDENTIAL")
	requireHostAdmission(t, s, &duplicate, "")
	mustApply(t, s, &duplicate, now)
	reissued := HostPrincipal{HostID: issued.HostID, Generation: s.Serial}
	if s.HostPrincipalActive(issued) || !s.HostPrincipalActive(reissued) {
		t.Fatal("reissuing the same host must never revive the revoked generation")
	}
}

func TestJoinedHostAdmissionFencesAgentRecoveryAndSessionBinding(t *testing.T) {
	s := NewState("hub", DefaultLimits())
	now := time.Unix(2, 0)
	for _, host := range []string{"joined", "peer", ""} {
		mustApply(t, s, &Op{
			Kind: OpRegister, Name: "agent-" + host, SessionID: "session-" + host,
			Nonce: "nonce-" + host, NewToken: "token-" + host, Agent: &AgentInfo{HostID: host},
		}, now)
	}
	mustApply(t, s, &Op{
		Kind:           OpHostCredentialAdd,
		HostCredential: &HostCredential{HostID: "joined", Label: "Desk", Verifier: strings.Repeat("a", 64)},
	}, now)
	p := HostPrincipal{HostID: "joined", Generation: s.Serial}
	s.Messages[100] = &Message{Serial: 100, Grant: "admin"}

	for _, tc := range []struct {
		label string
		op    Op
		code  string
	}{
		{"own token", Op{Kind: OpHeartbeat, Token: "token-joined"}, ""},
		{"foreign token", Op{Kind: OpHeartbeat, Token: "token-peer"}, "E_HOST_SCOPE"},
		{"invalid token", Op{Kind: OpHeartbeat, Token: "bad-token"}, "E_HOST_SCOPE"},
		{"unstamped token", Op{Kind: OpHeartbeat, Token: "token-"}, "E_HOST_SCOPE"},
		{
			"different asserted host",
			Op{Kind: OpUpdate, Token: "token-joined", Agent: &AgentInfo{HostID: "peer"}},
			"E_HOST_SCOPE",
		},
		{"admin op from hosted agent", Op{Kind: OpHostCredentialAdd}, "E_HOST_SCOPE"},
		{"own nonce recovery", Op{Kind: OpResume, Nonce: "nonce-joined", ResumeID: "own"}, ""},
		{"foreign nonce recovery", Op{Kind: OpResume, Nonce: "nonce-peer", ResumeID: "foreign"}, "E_HOST_SCOPE"},
		{
			"tokenless binding to unstamped session",
			Op{Kind: OpRegister, Name: "different", SessionID: "session-"},
			"E_HOST_SCOPE",
		},
		{
			"tokened binding to unstamped session",
			Op{Kind: OpBindSession, Token: "token-joined", SessionID: "session-"},
			"E_HOST_SCOPE",
		},
		{
			"reply that would grant authority",
			Op{Kind: OpRespond, Token: "token-joined", MsgSerial: 100, Disposition: "approve"},
			"E_HOST_SCOPE",
		},
	} {
		t.Run(tc.label, func(t *testing.T) {
			tc.op.HostPrincipal = p
			requireHostAdmission(t, s, &tc.op, tc.code)
		})
	}
	expired := Op{Kind: OpHeartbeat, Token: "token-joined", HostPrincipal: HostPrincipal{HostID: p.HostID}}
	requireHostAdmission(t, s, &expired, "E_HOST_CREDENTIAL")
}

func requireHostAdmission(t *testing.T, s *State, op *Op, code string) {
	t.Helper()
	before := s.Serial
	err := s.Admit(op)
	var refusal *Error
	if code == "" && err != nil || code != "" && (!errors.As(err, &refusal) || refusal.Code != code) {
		t.Fatalf("Admit(%s): got %v, want code %q", op.Kind, err, code)
	}
	if s.Serial != before {
		t.Fatal("admission changed the replayable serial")
	}
}

func TestHostCredentialOpsFoldTheirLifecycle(t *testing.T) {
	const host = "remote-fixture"
	state := NewState("hub-fixture", DefaultLimits())
	for i, record := range []string{
		`{"kind":"host_credential_add","host_credential":{"host_id":"remote-fixture","label":"Desk","verifier":"` + strings.Repeat("a", 64) + `"}}`,
		`{"kind":"host_credential_revoke","host_credential":{"host_id":"remote-fixture"}}`,
	} {
		var op Op
		if err := json.Unmarshal([]byte(record), &op); err != nil {
			t.Fatal(err)
		}
		result, events, err := state.Apply(&op, time.Unix(int64(i+1), 0))
		if err != nil || result["host_id"] != host || len(events) != 1 || state.Serial != uint64(i+1) {
			t.Fatalf("fold %s: result=%v events=%v serial=%d err=%v", op.Kind, result, events, state.Serial, err)
		}
		encoded, err := json.Marshal(events)
		if err != nil || strings.Contains(string(encoded), strings.Repeat("a", 64)) {
			t.Fatalf("event exposed credential verifier: %s (%v)", encoded, err)
		}
	}
}
