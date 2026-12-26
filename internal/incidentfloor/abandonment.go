// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package incidentfloor

import (
	"crypto/ed25519"
	"errors"

	"github.com/agenxy/dibs/internal/core"
)

const abandonmentDomain = "Dibs ordinary restore grant abandonment v1\n"

// Abandonment binds the operator's fence of a replacement and its supervisor
// to the exact previously reserved grant. Its writes are abandoned.
type Abandonment struct {
	Version      int                `json:"version"`
	GrantDigest  string             `json:"grant_sha256"`
	Board        string             `json:"board"`
	Floor        core.IncidentFloor `json:"floor"`
	Installation string             `json:"installation"`
	Machine      string             `json:"machine"`
	Host         string             `json:"host_id"`
	Fence        FenceAttestation   `json:"destination_fence"`
}

// SignedAbandonment is the durable offline issuer record. A later grant
// incorporates its signed body as well.
type SignedAbandonment struct {
	Abandonment Abandonment `json:"abandonment"`
	Signature   []byte      `json:"signature"`
}

// SignAbandonment records explicit fenced abandonment of an ordinary grant.
func SignAbandonment(a Abandonment, key ed25519.PrivateKey) (SignedAbandonment, error) {
	if err := a.Fence.Validate(); err != nil {
		return SignedAbandonment{}, err
	}
	sig, err := signArtifact(abandonmentDomain, a, key)
	return SignedAbandonment{Abandonment: a, Signature: sig}, err
}

// Verify checks the custody signature and the exact previous grant binding.
func (s SignedAbandonment) Verify(previous SignedRestore, pin string) error {
	a := s.Abandonment
	if a != AbandonmentFor(previous, a.Fence) {
		return errors.New("abandonment does not identify the exact previous grant and destination")
	}
	if err := a.Fence.Validate(); err != nil {
		return err
	}
	return verifyArtifact(abandonmentDomain, a, s.Signature, pin)
}

// AbandonmentFor describes the exact previously reserved destination.
func AbandonmentFor(previous SignedRestore, fence FenceAttestation) Abandonment {
	req := previous.Grant.Request
	return Abandonment{
		Version: 1, GrantDigest: previous.Digest(), Board: req.Archive.Board, Floor: previous.Grant.Floor,
		Installation: req.Installation, Machine: req.Machine, Host: req.Host, Fence: fence,
	}
}

func (a Abandonment) validateForHigherGrant(g RestoreGrant) error {
	if a.Version != 1 || !hexDigest(a.GrantDigest, 64) || a.Board != g.Request.Archive.Board ||
		a.Floor.Number != g.PriorNumber || a.Floor.Number == 0 || !hexDigest(a.Floor.Binding, 32) {
		return errors.New("abandonment must identify the exact prior restore generation")
	}
	if !hexDigest(a.Installation, 32) || !hexDigest(a.Machine, 32) || !validAttestation(a.Host, 256) {
		return errors.New("abandonment must identify the prior destination installation, machine and host")
	}
	if g.PreviousFence != nil || !g.AcceptOlder || g.Request.Archive.Generation >= a.Floor.Number {
		return errors.New("use the abandonment fence and explicitly accept an earlier enrolled archive")
	}
	return a.Fence.Validate()
}
