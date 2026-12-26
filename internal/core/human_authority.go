// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

// HumanAuthorityKind identifies verified authority, never a caller's label or
// a hostname. These types are admission inputs only: not Op or State fields,
// not JSON credentials, and not a new enrollment protocol.
type HumanAuthorityKind uint8

// Human authority kinds are closed; unknown or legacy input cannot become a seat.
const (
	HumanAuthorityUnknown HumanAuthorityKind = iota
	HumanAuthorityCoordination
	HumanAuthorityHelper
	HumanAuthoritySeat
	HumanAuthorityLegacy
	HumanAuthorityCustodian
)

// HumanAuthorityAction groups the seventeen rows of HUMAN-ANSWER-ISOLATION.md.
// Adapters must classify the operation, including ordinary human-token ops;
// callers must not select their own action or pass verified facts in JSON.
type HumanAuthorityAction uint8

// Human authority actions follow the reviewed matrix; zero is never classified.
const (
	HumanAuthorityUnclassified HumanAuthorityAction = iota
	HumanAuthorityOldHostEnrollment
	HumanAuthorityOldPasswordEnrollment
	HumanAuthoritySeatEnrollment
	HumanAuthoritySession
	HumanAuthorityAnswer
	HumanAuthorityNativeRead
	HumanAuthorityNativeAnswer
	HumanAuthorityNativeDevices
	HumanAuthorityHumanWrite
	HumanAuthorityOldBearerBootstrap
	HumanAuthorityHostCredential
	HumanAuthorityInvitation
	HumanAuthorityAgentRecovery
	HumanAuthoritySeatRevocation
	HumanAuthorityRestore
	HumanAuthorityRollback
	HumanAuthorityAdministration
)

// HumanAuthorityPolicy is an explicit decision input, not a runtime setting.
// Part A deliberately has NO production caller, setter or durable policy field.
// The zero value leaves existing admission untouched. Later wiring belongs in
// Admit, never Apply: replay must not re-evaluate authentication evidence.
type HumanAuthorityPolicy struct {
	Protected  bool
	BoardID    string
	Generation uint64
}

// HumanAuthorityPrincipal is the engine's normalized principal. ID names the
// authenticated issuance, not the transport address. A seat's generation and
// policy generation must still match the writer's current verified facts.
type HumanAuthorityPrincipal struct {
	Kind             HumanAuthorityKind
	ID               string
	BoardID          string
	Generation       uint64
	PolicyGeneration uint64
	// MayEnroll is the explicit E enrollment/admin delegation, not an answer grant.
	MayEnroll bool
}

// HumanAuthorityRequest binds the normalized action to a bounded context digest.
// The engine must bind that digest to the exact board, question/version, choice,
// reply/attachments and action. Core neither hashes content nor verifies keys.
type HumanAuthorityRequest struct {
	Action  HumanAuthorityAction
	Context [32]byte
}

// HumanAuthorityFacts contain verified, per-request facts, not raw secrets or
// signatures. The engine verifies crypto/kernel evidence off-writer and rechecks
// current generation, freshness and scope at admission. No field is a substitute
// for that verification. NativePeerVerified means kernel AND pinned-code proof.
// CustodyVerified authenticates the external floor, not the caller's kind.
type HumanAuthorityFacts struct {
	SourceVerified            bool
	CurrentGeneration         uint64
	ProofVerified             bool
	BoundAction               HumanAuthorityAction
	BoundContext              [32]byte
	Fresh                     bool
	NativePeerVerified        bool
	ExistingPermission        bool
	CustodyVerified           bool
	CustodyFloorGeneration    uint64
	RequestedPolicyGeneration uint64
}

// AdmitHumanAuthority is the shared PURE decision model, not a shipped gate.
// Part A has no runtime effect, no activation route and no protection claim.
// B will route existing surfaces through it; C will prove their refusals. The
// tests here prove only decisions, not seat enrollment or native custody.
func AdmitHumanAuthority(
	policy HumanAuthorityPolicy, principal HumanAuthorityPrincipal,
	request HumanAuthorityRequest, facts HumanAuthorityFacts,
) error {
	if !policy.Protected {
		return nil
	}
	if !humanAuthoritySourceCurrent(policy, principal, facts) || !facts.ExistingPermission {
		return humanAuthorityRefusal()
	}
	if principal.Kind == HumanAuthorityCoordination {
		if humanAuthorityCoordinationAction(request.Action) {
			return nil
		}
		return humanAuthorityRefusal()
	}
	if !humanAuthorityProofCurrent(policy, principal, request, facts) {
		return humanAuthorityRefusal()
	}
	if principal.Kind == HumanAuthorityCustodian {
		if humanAuthorityCustodyAllowed(policy, principal, request.Action, facts) {
			return nil
		}
		return humanAuthorityRefusal()
	}
	if principal.Kind != HumanAuthorityHelper && principal.Kind != HumanAuthoritySeat {
		return humanAuthorityRefusal()
	}
	if humanAuthoritySeatAction(principal, request.Action, facts.NativePeerVerified,
		humanAuthorityFloorCurrent(policy, facts)) {
		return nil
	}
	return humanAuthorityRefusal()
}

func humanAuthoritySourceCurrent(
	p HumanAuthorityPolicy, principal HumanAuthorityPrincipal, f HumanAuthorityFacts,
) bool {
	return validEnrollmentID(p.BoardID) && p.Generation != 0 &&
		f.SourceVerified && validEnrollmentID(principal.ID) && principal.BoardID == p.BoardID &&
		principal.Generation != 0 && principal.Generation == f.CurrentGeneration
}

func humanAuthorityProofCurrent(
	p HumanAuthorityPolicy, principal HumanAuthorityPrincipal,
	r HumanAuthorityRequest, f HumanAuthorityFacts,
) bool {
	return principal.PolicyGeneration == p.Generation && f.ProofVerified && f.Fresh && r.Action == f.BoundAction &&
		r.Context != ([32]byte{}) && r.Context == f.BoundContext
}

func humanAuthorityCoordinationAction(a HumanAuthorityAction) bool {
	return a == HumanAuthorityHostCredential || a == HumanAuthorityInvitation || a == HumanAuthorityAgentRecovery
}

func humanAuthoritySeatAction(p HumanAuthorityPrincipal, a HumanAuthorityAction, nativePeer, floorCurrent bool) bool {
	switch a {
	case HumanAuthoritySession, HumanAuthorityAnswer, HumanAuthorityHumanWrite:
		return true
	case HumanAuthorityNativeRead, HumanAuthorityNativeAnswer:
		return p.Kind == HumanAuthorityHelper && nativePeer
	case HumanAuthorityNativeDevices:
		return p.Kind == HumanAuthorityHelper && nativePeer && p.MayEnroll && floorCurrent
	case HumanAuthoritySeatEnrollment, HumanAuthorityHostCredential, HumanAuthorityInvitation,
		HumanAuthorityAgentRecovery, HumanAuthoritySeatRevocation, HumanAuthorityAdministration:
		// E authority is not permission to lower policy. The same external
		// floor applies to delegated seats/helpers and to offline custodians.
		return p.MayEnroll && floorCurrent
	default:
		// Includes every retired bootstrap and any unclassified future action.
		return false
	}
}

func humanAuthorityCustodyAllowed(
	policy HumanAuthorityPolicy, principal HumanAuthorityPrincipal,
	action HumanAuthorityAction, facts HumanAuthorityFacts,
) bool {
	if !principal.MayEnroll || !humanAuthorityFloorCurrent(policy, facts) {
		return false
	}
	return action == HumanAuthoritySeatEnrollment || action == HumanAuthoritySeatRevocation ||
		action == HumanAuthorityRestore || action == HumanAuthorityRollback
}

func humanAuthorityFloorCurrent(policy HumanAuthorityPolicy, facts HumanAuthorityFacts) bool {
	return facts.CustodyVerified && facts.CustodyFloorGeneration != 0 &&
		facts.RequestedPolicyGeneration >= max(policy.Generation, facts.CustodyFloorGeneration)
}

func humanAuthorityRefusal() error {
	return errf("E_HUMAN_AUTHORITY",
		"use an independently enrolled trusted seat; ask its enrollment authority to review missing or revoked access",
		"human authority needs a current independently verified source and action-bound proof")
}
