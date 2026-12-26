// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// Literal expectations are the reviewed 17x5 matrix, not calculated by the
// decision under test. Helpers/seats here are synthetic verified facts only.
// Their allowed cells do NOT demonstrate any enrollment or runtime surface.
var humanAuthorityMatrix = []struct {
	row    string
	action HumanAuthorityAction
	allow  [5]bool // coordination, helper, trusted seat, legacy, unknown
}{
	{"01", HumanAuthorityOldHostEnrollment, [5]bool{}},
	{"02", HumanAuthorityOldPasswordEnrollment, [5]bool{}},
	{"03", HumanAuthoritySeatEnrollment, [5]bool{false, true, true, false, false}},
	{"04", HumanAuthoritySession, [5]bool{false, true, true, false, false}},
	{"05", HumanAuthorityAnswer, [5]bool{false, true, true, false, false}},
	{"06", HumanAuthorityNativeRead, [5]bool{false, true, false, false, false}},
	{"07", HumanAuthorityNativeAnswer, [5]bool{false, true, false, false, false}},
	{"08", HumanAuthorityNativeDevices, [5]bool{false, true, false, false, false}},
	{"09", HumanAuthorityHumanWrite, [5]bool{false, true, true, false, false}},
	{"10", HumanAuthorityOldBearerBootstrap, [5]bool{}},
	{"11", HumanAuthorityHostCredential, [5]bool{true, true, true, false, false}},
	{"12", HumanAuthorityInvitation, [5]bool{true, true, true, false, false}},
	{"13", HumanAuthorityAgentRecovery, [5]bool{true, true, true, false, false}},
	{"14", HumanAuthoritySeatRevocation, [5]bool{false, true, true, false, false}},
	{"15", HumanAuthorityRestore, [5]bool{}},
	{"16", HumanAuthorityRollback, [5]bool{}},
	{"17", HumanAuthorityAdministration, [5]bool{false, true, true, false, false}},
}

func authorityInputs() (HumanAuthorityPolicy, HumanAuthorityPrincipal, HumanAuthorityRequest, HumanAuthorityFacts) {
	context := [32]byte{1, 2, 3}
	return HumanAuthorityPolicy{Protected: true, BoardID: "test-board", Generation: 3},
		HumanAuthorityPrincipal{
			Kind: HumanAuthorityHelper, ID: "test-source", BoardID: "test-board",
			Generation: 7, PolicyGeneration: 3, MayEnroll: true,
		},
		HumanAuthorityRequest{Action: HumanAuthorityAnswer, Context: context},
		HumanAuthorityFacts{
			SourceVerified: true, CurrentGeneration: 7, ProofVerified: true,
			BoundAction: HumanAuthorityAnswer, BoundContext: context, Fresh: true, NativePeerVerified: true,
			ExistingPermission: true, CustodyVerified: true,
			CustodyFloorGeneration: 3, RequestedPolicyGeneration: 3,
		}
}

func TestHumanAuthorityMatrix(t *testing.T) {
	principals := []struct {
		name string
		kind HumanAuthorityKind
	}{
		{"C", HumanAuthorityCoordination},
		{"H", HumanAuthorityHelper},
		{"T", HumanAuthoritySeat},
		{"L", HumanAuthorityLegacy},
		{"U", HumanAuthorityUnknown},
	}
	if len(humanAuthorityMatrix) != 17 {
		t.Fatal("reviewed matrix must retain all seventeen operation groups")
	}
	for _, row := range humanAuthorityMatrix {
		for i, column := range principals {
			t.Run("T"+row.row+"-"+column.name, func(t *testing.T) {
				policy, principal, request, facts := authorityInputs()
				principal.Kind, request.Action = column.kind, row.action
				facts.BoundAction = row.action
				err := AdmitHumanAuthority(policy, principal, request, facts)
				if row.allow[i] {
					if err != nil {
						t.Fatalf("qualified decision refused: %v", err)
					}
				} else {
					requireHumanAuthorityRefusal(t, err)
				}
				policy.Protected = false
				if err := AdmitHumanAuthority(policy, principal, request, facts); err != nil {
					t.Fatalf("OFF decision changed existing admission: %v", err)
				}
			})
		}
	}
}

func requireHumanAuthorityRefusal(t *testing.T, err error) {
	t.Helper()
	var fault *Error
	if !errors.As(err, &fault) || fault.Code != "E_HUMAN_AUTHORITY" || fault.Hint == "" {
		t.Fatalf("expected instructive human-authority refusal, got %v", err)
	}
}

func TestHumanAuthorityProofAndIdentity(t *testing.T) {
	cases := []struct {
		name   string
		change func(*HumanAuthorityPolicy, *HumanAuthorityPrincipal, *HumanAuthorityRequest, *HumanAuthorityFacts)
	}{
		{"source-unverified", func(_ *HumanAuthorityPolicy, _ *HumanAuthorityPrincipal, _ *HumanAuthorityRequest, f *HumanAuthorityFacts) {
			f.SourceVerified = false
		}},
		{"source-missing", func(_ *HumanAuthorityPolicy, p *HumanAuthorityPrincipal, _ *HumanAuthorityRequest, _ *HumanAuthorityFacts) {
			p.ID = ""
		}},
		{"source-oversize", func(_ *HumanAuthorityPolicy, p *HumanAuthorityPrincipal, _ *HumanAuthorityRequest, _ *HumanAuthorityFacts) {
			p.ID = strings.Repeat("x", 161)
		}},
		{"source-whitespace", func(_ *HumanAuthorityPolicy, p *HumanAuthorityPrincipal, _ *HumanAuthorityRequest, _ *HumanAuthorityFacts) {
			p.ID = "not a source"
		}},
		{"wrong-board", func(_ *HumanAuthorityPolicy, p *HumanAuthorityPrincipal, _ *HumanAuthorityRequest, _ *HumanAuthorityFacts) {
			p.BoardID = "other-board"
		}},
		{"missing-board", func(p *HumanAuthorityPolicy, _ *HumanAuthorityPrincipal, _ *HumanAuthorityRequest, _ *HumanAuthorityFacts) {
			p.BoardID = ""
		}},
		{"missing-policy", func(p *HumanAuthorityPolicy, _ *HumanAuthorityPrincipal, _ *HumanAuthorityRequest, _ *HumanAuthorityFacts) {
			p.Generation = 0
		}},
		{"old-policy", func(_ *HumanAuthorityPolicy, p *HumanAuthorityPrincipal, _ *HumanAuthorityRequest, _ *HumanAuthorityFacts) {
			p.PolicyGeneration--
		}},
		{"future-policy", func(_ *HumanAuthorityPolicy, p *HumanAuthorityPrincipal, _ *HumanAuthorityRequest, _ *HumanAuthorityFacts) {
			p.PolicyGeneration++
		}},
		{"missing-issuance", func(_ *HumanAuthorityPolicy, p *HumanAuthorityPrincipal, _ *HumanAuthorityRequest, _ *HumanAuthorityFacts) {
			p.Generation = 0
		}},
		{"revoked-issuance", func(_ *HumanAuthorityPolicy, _ *HumanAuthorityPrincipal, _ *HumanAuthorityRequest, f *HumanAuthorityFacts) {
			f.CurrentGeneration++
		}},
		{"unverified-proof", func(_ *HumanAuthorityPolicy, _ *HumanAuthorityPrincipal, _ *HumanAuthorityRequest, f *HumanAuthorityFacts) {
			f.ProofVerified = false
		}},
		{"stale-proof", func(_ *HumanAuthorityPolicy, _ *HumanAuthorityPrincipal, _ *HumanAuthorityRequest, f *HumanAuthorityFacts) {
			f.Fresh = false
		}},
		{"existing-permission-refused", func(_ *HumanAuthorityPolicy, _ *HumanAuthorityPrincipal, _ *HumanAuthorityRequest, f *HumanAuthorityFacts) {
			f.ExistingPermission = false
		}},
		{"missing-context", func(_ *HumanAuthorityPolicy, _ *HumanAuthorityPrincipal, r *HumanAuthorityRequest, _ *HumanAuthorityFacts) {
			r.Context = [32]byte{}
		}},
		{"changed-context", func(_ *HumanAuthorityPolicy, _ *HumanAuthorityPrincipal, r *HumanAuthorityRequest, _ *HumanAuthorityFacts) {
			r.Context[0]++
		}},
		{"changed-action", func(_ *HumanAuthorityPolicy, _ *HumanAuthorityPrincipal, r *HumanAuthorityRequest, _ *HumanAuthorityFacts) {
			r.Action = HumanAuthorityHumanWrite
		}},
		{"unknown-action", func(_ *HumanAuthorityPolicy, _ *HumanAuthorityPrincipal, r *HumanAuthorityRequest, f *HumanAuthorityFacts) {
			r.Action = HumanAuthorityUnclassified
			f.BoundAction = r.Action
		}},
		{"future-action", func(_ *HumanAuthorityPolicy, _ *HumanAuthorityPrincipal, r *HumanAuthorityRequest, f *HumanAuthorityFacts) {
			r.Action = HumanAuthorityAction(255)
			f.BoundAction = r.Action
		}},
		{"future-kind", func(_ *HumanAuthorityPolicy, p *HumanAuthorityPrincipal, _ *HumanAuthorityRequest, _ *HumanAuthorityFacts) {
			p.Kind = HumanAuthorityKind(255)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			policy, principal, request, facts := authorityInputs()
			tc.change(&policy, &principal, &request, &facts)
			requireHumanAuthorityRefusal(t, AdmitHumanAuthority(policy, principal, request, facts))
			policy.Protected = false
			if err := AdmitHumanAuthority(policy, principal, request, facts); err != nil {
				t.Fatalf("OFF must ignore this dormant model: %v", err)
			}
		})
	}
}

func TestHumanAuthorityScopedPermissions(t *testing.T) {
	for _, action := range []HumanAuthorityAction{
		HumanAuthoritySeatEnrollment, HumanAuthorityNativeDevices, HumanAuthorityHostCredential,
		HumanAuthorityInvitation, HumanAuthorityAgentRecovery, HumanAuthoritySeatRevocation, HumanAuthorityAdministration,
	} {
		t.Run(fmt.Sprint(action)+"-delegation", func(t *testing.T) {
			policy, principal, request, facts := authorityInputs()
			request.Action, principal.MayEnroll = action, false
			facts.BoundAction = action
			requireHumanAuthorityRefusal(t, AdmitHumanAuthority(policy, principal, request, facts))
		})
	}
	for _, action := range []HumanAuthorityAction{HumanAuthorityNativeRead, HumanAuthorityNativeAnswer, HumanAuthorityNativeDevices} {
		t.Run(fmt.Sprint(action)+"-kernel", func(t *testing.T) {
			policy, principal, request, facts := authorityInputs()
			request.Action, facts.NativePeerVerified = action, false
			facts.BoundAction = action
			requireHumanAuthorityRefusal(t, AdmitHumanAuthority(policy, principal, request, facts))
		})
	}
	for _, action := range []HumanAuthorityAction{HumanAuthorityHostCredential, HumanAuthorityInvitation, HumanAuthorityAgentRecovery} {
		t.Run(fmt.Sprint(action)+"-coordination", func(t *testing.T) {
			policy, principal, request, facts := authorityInputs()
			principal.Kind, principal.PolicyGeneration = HumanAuthorityCoordination, 0
			request.Action = action
			facts.BoundAction = action
			facts.ProofVerified, facts.Fresh, facts.ExistingPermission = false, false, true
			facts.CustodyVerified, facts.CustodyFloorGeneration, facts.RequestedPolicyGeneration = false, 0, 0
			if err := AdmitHumanAuthority(policy, principal, request, facts); err != nil {
				t.Fatalf("existing coordination scope must remain possible: %v", err)
			}
			facts.ExistingPermission = false
			requireHumanAuthorityRefusal(t, AdmitHumanAuthority(policy, principal, request, facts))
		})
	}
}

func TestHumanAuthorityIndependentCustody(t *testing.T) {
	for _, action := range []HumanAuthorityAction{HumanAuthoritySeatEnrollment, HumanAuthoritySeatRevocation, HumanAuthorityRestore, HumanAuthorityRollback} {
		t.Run(fmt.Sprint(action), func(t *testing.T) {
			policy, principal, request, facts := authorityInputs()
			principal.Kind, request.Action = HumanAuthorityCustodian, action
			facts.BoundAction = action
			if err := AdmitHumanAuthority(policy, principal, request, facts); err != nil {
				t.Fatalf("independent custody decision refused: %v", err)
			}
			facts.CustodyVerified = false
			requireHumanAuthorityRefusal(t, AdmitHumanAuthority(policy, principal, request, facts))
			facts.CustodyVerified, principal.MayEnroll = true, false
			requireHumanAuthorityRefusal(t, AdmitHumanAuthority(policy, principal, request, facts))
		})
	}
	for _, floor := range []uint64{0, 4} {
		policy, principal, request, facts := authorityInputs()
		principal.Kind, request.Action = HumanAuthorityCustodian, HumanAuthorityRestore
		facts.BoundAction = request.Action
		facts.CustodyFloorGeneration = floor
		requireHumanAuthorityRefusal(t, AdmitHumanAuthority(policy, principal, request, facts))
	}
	policy, principal, request, facts := authorityInputs()
	principal.Kind, request.Action = HumanAuthorityCustodian, HumanAuthorityRestore
	facts.BoundAction = request.Action
	facts.RequestedPolicyGeneration = 2
	requireHumanAuthorityRefusal(t, AdmitHumanAuthority(policy, principal, request, facts))
	policy, principal, request, facts = authorityInputs()
	principal.Kind, request.Action = HumanAuthorityCustodian, HumanAuthorityAnswer
	requireHumanAuthorityRefusal(t, AdmitHumanAuthority(policy, principal, request, facts))
}

func TestHumanAuthorityZeroPolicyAddsNoRule(t *testing.T) {
	if err := AdmitHumanAuthority(HumanAuthorityPolicy{}, HumanAuthorityPrincipal{},
		HumanAuthorityRequest{}, HumanAuthorityFacts{}); err != nil {
		t.Fatalf("zero-value OFF policy must add no admission rule: %v", err)
	}
}

func TestHumanAuthorityDelegationCannotLowerPolicy(t *testing.T) {
	for _, kind := range []HumanAuthorityKind{HumanAuthorityHelper, HumanAuthoritySeat} {
		for _, action := range []HumanAuthorityAction{
			HumanAuthoritySeatEnrollment, HumanAuthorityNativeDevices, HumanAuthorityHostCredential,
			HumanAuthorityInvitation, HumanAuthorityAgentRecovery, HumanAuthoritySeatRevocation, HumanAuthorityAdministration,
		} {
			if kind == HumanAuthoritySeat && action == HumanAuthorityNativeDevices {
				continue // Native devices require a verified local helper, not a remote seat.
			}
			t.Run(fmt.Sprintf("kind%d-action%d", kind, action), func(t *testing.T) {
				for _, tc := range []struct {
					name     string
					request  uint64
					floor    uint64
					verified bool
					allow    bool
				}{
					{"zero-request", 0, 3, true, false},
					{"below-current", 2, 3, true, false},
					{"below-external-floor", 4, 5, true, false},
					{"missing-floor", 3, 0, true, false},
					{"unverified-floor", 3, 3, false, false},
					{"current", 3, 3, true, true},
					{"advanced-floor", 5, 5, true, true},
					{"advanced-request", 6, 5, true, true},
				} {
					t.Run(tc.name, func(t *testing.T) {
						policy, principal, request, facts := authorityInputs()
						principal.Kind, request.Action, facts.BoundAction = kind, action, action
						facts.RequestedPolicyGeneration = tc.request
						facts.CustodyFloorGeneration, facts.CustodyVerified = tc.floor, tc.verified
						err := AdmitHumanAuthority(policy, principal, request, facts)
						if tc.allow {
							if err != nil {
								t.Fatalf("current/advanced delegated action refused: %v", err)
							}
						} else {
							requireHumanAuthorityRefusal(t, err)
						}
						policy.Protected = false
						if err := AdmitHumanAuthority(policy, principal, request, facts); err != nil {
							t.Fatalf("dormant policy changed OFF decision: %v", err)
						}
					})
				}
			})
		}
	}
}
