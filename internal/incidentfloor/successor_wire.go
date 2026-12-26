// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package incidentfloor

import (
	"crypto/ed25519"
	"errors"
	"strings"

	"github.com/agenxy/dibs/internal/core"
)

const (
	readyDomain     = "Dibs protected replacement ready v1\n"
	successorDomain = "Dibs incident successor signer enrollment v1\n"
)

// ReadyReceipt binds the observed replacement cut to an exact committed grant.
// Its signer is the replacement's backup signer, not the offline custodian.
type ReadyReceipt struct {
	Version      int                `json:"version"`
	GrantDigest  string             `json:"grant_sha256"`
	Cut          Cut                `json:"cut"`
	Floor        core.IncidentFloor `json:"floor"`
	Installation string             `json:"installation"`
	Host         string             `json:"host_id"`
	Signer       string             `json:"signer"`
}

// SignedReady is a ready receipt signed by the replacement backup key.
type SignedReady struct {
	Receipt   ReadyReceipt `json:"receipt"`
	Signature []byte       `json:"signature"`
}

// SuccessorEnrollment records an operator's fingerprint comparison. It does
// not claim that the software witnessed the operator at the replacement.
type SuccessorEnrollment struct {
	Version                int         `json:"version"`
	Ready                  SignedReady `json:"ready"`
	Operator               string      `json:"operator"`
	Fingerprint            string      `json:"observed_ready_sha256"`
	PreviousReady          string      `json:"previous_ready_sha256,omitempty"`
	PreviousCheckpoint     string      `json:"previous_checkpoint_sha256,omitempty"`
	AcceptUncertainLineage bool        `json:"accept_uncertain_lineage,omitempty"`
}

// SignedSuccessor certifies a successor signer under the offline custodian pin.
type SignedSuccessor struct {
	Enrollment SuccessorEnrollment `json:"enrollment"`
	Signature  []byte              `json:"signature"`
}

// DecodeSignedReady reads the bounded replacement receipt transfer file.
func DecodeSignedReady(raw []byte) (SignedReady, error) {
	var ready SignedReady
	err := decode(raw, &ready)
	return ready, err
}

// DecodeSignedSuccessor reads the bounded successor certificate transfer file.
func DecodeSignedSuccessor(raw []byte) (SignedSuccessor, error) {
	var enrollment SignedSuccessor
	err := decode(raw, &enrollment)
	return enrollment, err
}

func (r ReadyReceipt) matches(request RestoreRequest, floor core.IncidentFloor, grant string) bool {
	return r.GrantDigest == grant && r.Cut.Board == request.Archive.Board &&
		r.Cut.KeyID == request.KeyID && r.Cut.Machine == request.Machine && r.Floor == floor &&
		r.Installation == request.Installation && r.Host == request.Host &&
		r.Signer == request.SuccessorSigner && r.Cut.Serial > request.Archive.Serial
}

// VerifyGrant checks the replacement signature and binds it to the exact grant.
func (s SignedReady) VerifyGrant(grant SignedRestore) error {
	if err := s.verify(); err != nil {
		return err
	}
	if !s.Receipt.matches(grant.Grant.Request, grant.Grant.Floor, grant.Digest()) {
		return errors.New("ready receipt must match the latest reserved grant and its replacement signer")
	}
	return nil
}

func (s SignedReady) verify() error {
	r := s.Receipt
	if r.Version != 1 || r.Floor.Number == 0 || !hexDigest(r.Floor.Binding, 32) ||
		!hexDigest(r.GrantDigest, 64) || !hexDigest(r.Installation, 32) || r.Host == "" ||
		len(r.Host) > 256 || strings.ContainsAny(r.Host, " \r\n\t\x00") || r.Cut.Serial == 0 {
		return errors.New("invalid successor ready receipt")
	}
	if err := r.Cut.validate(); err != nil {
		return err
	}
	if err := verifyArtifact(readyDomain, r, s.Signature, r.Signer); err != nil {
		return errors.New("ready receipt signature does not match the replacement backup signer")
	}
	return nil
}

// Fingerprint identifies the exact signed receipt across transfer formatting.
func (s SignedReady) Fingerprint() string { return artifactDigest(s) }

func (e SuccessorEnrollment) validate() error {
	if e.Version != 1 || !validAttestation(e.Operator, 256) || e.Fingerprint != e.Ready.Fingerprint() {
		return errors.New("record the named operator and exact ready fingerprint compared at the replacement")
	}
	if e.AcceptUncertainLineage {
		if !hexDigest(e.PreviousReady, 64) || !hexDigest(e.PreviousCheckpoint, 64) {
			return errors.New("renewal must record the prior ready receipt and custody checkpoint")
		}
	} else if e.PreviousReady != "" || e.PreviousCheckpoint != "" {
		return errors.New("renewal must explicitly accept uncertain ancestry and possible lost writes")
	}
	return e.Ready.verify()
}

// VerifyRenewal checks that this certificate extends the enrollment history
// without changing the identity assigned to the generation. It does not
// assert ledger ancestry across compaction.
func (e SuccessorEnrollment) VerifyRenewal(previous SuccessorEnrollment) error {
	if !e.AcceptUncertainLineage || e.PreviousReady != previous.Ready.Fingerprint() ||
		!e.Ready.Receipt.follows(previous.Ready.Receipt) {
		return errors.New("renewal must advance the exact enrolled replacement to a higher serial")
	}
	return nil
}

func (r ReadyReceipt) follows(previous ReadyReceipt) bool {
	return r.Cut.Serial > previous.Cut.Serial && r.GrantDigest == previous.GrantDigest &&
		r.Floor == previous.Floor && r.Installation == previous.Installation && r.Host == previous.Host &&
		r.Cut.Board == previous.Cut.Board && r.Cut.Machine == previous.Cut.Machine &&
		r.Cut.KeyID == previous.Cut.KeyID && r.Signer == previous.Signer
}

// SignSuccessor authenticates the replacement receipt and operator comparison.
func SignSuccessor(e SuccessorEnrollment, key ed25519.PrivateKey) (SignedSuccessor, error) {
	if err := e.validate(); err != nil {
		return SignedSuccessor{}, err
	}
	sig, err := signArtifact(successorDomain, e, key)
	return SignedSuccessor{Enrollment: e, Signature: sig}, err
}

// Verify authenticates the successor certificate and its embedded ready receipt.
func (s SignedSuccessor) Verify(pin string) error {
	if err := s.Enrollment.validate(); err != nil {
		return err
	}
	return verifyArtifact(successorDomain, s.Enrollment, s.Signature, pin)
}
