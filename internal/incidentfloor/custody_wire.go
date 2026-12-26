// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package incidentfloor

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

const (
	enrollmentDomain = "Dibs incident custody enrollment v1\n"
	restoreDomain    = "Dibs incident ordinary restore v1\n"
)

// Enrollment binds a custodian to a particular initial board cut and backup
// receipt signer. The server obtains the custodian public pin independently.
type Enrollment struct {
	Version      int    `json:"version"`
	Source       Cut    `json:"source"`
	BackupSigner string `json:"backup_signer"`
	BackupHub    string `json:"backup_hub"`
}

// SignedEnrollment carries the initial board enrollment and its custody signature.
type SignedEnrollment struct {
	Enrollment Enrollment `json:"enrollment"`
	Signature  []byte     `json:"signature"`
}

// Archive is the received and verified encrypted backup and exact replay cut.
type Archive struct {
	Generation uint64    `json:"generation,omitempty"`
	Digest     string    `json:"sha256"`
	Board      string    `json:"board"`
	Serial     uint64    `json:"serial"`
	Head       string    `json:"head"`
	At         time.Time `json:"at"`
}

// RestoreRequest matches one clean destination's private outside challenge
// against the independently restored, still-cold backup image.
type RestoreRequest struct {
	Version         int                `json:"version"`
	Archive         Archive            `json:"archive"`
	Image           string             `json:"image_sha256"`
	KeyID           string             `json:"board_key_id"`
	SourceFloor     core.IncidentFloor `json:"source_floor"`
	Mode            string             `json:"mode,omitempty"`
	FormerMachine   string             `json:"former_machine,omitempty"`
	Installation    string             `json:"installation"`
	Host            string             `json:"host_id"`
	ReuseHost       bool               `json:"reuse_local_host"`
	Challenge       string             `json:"challenge"`
	Machine         string             `json:"machine"`
	SuccessorSigner string             `json:"successor_signer,omitempty"`
}

// FenceAttestation records either a checked fence or the named operator
// attesting a dead, non-suspect former writer. Software cannot prove it.
type FenceAttestation struct {
	Mode   string `json:"mode"`
	Person string `json:"person"`
	Reason string `json:"reason"`
}

// TransferLimit bounds each offline JSON artifact, including its final newline.
const TransferLimit = 8 << 10

// SameComputerRebuild is the explicit restore mode after trusted disk loss
// or reinstall on the same computer.
const SameComputerRebuild = "same-computer-rebuild"

// Retirement records the named operator's decision about the old disk or
// installation and its writer and supervisor. Fence supplies the name and reason.
type Retirement struct {
	Installation string `json:"installation"`
	Disposition  string `json:"disposition"`
}

// OrdinaryLoss is the only incident class this offline grant version admits.
const OrdinaryLoss = "ordinary-loss"

// RestoreGrant records a single generation reservation for an exact replacement.
type RestoreGrant struct {
	Incident         string             `json:"incident"`
	Version          int                `json:"version"`
	Request          RestoreRequest     `json:"request"`
	Newest           Archive            `json:"newest_verified_archive"`
	AcceptOlder      bool               `json:"explicit_older_cut"`
	PriorNumber      uint64             `json:"prior_number"`
	Floor            core.IncidentFloor `json:"floor"`
	PreviousFence    *FenceAttestation  `json:"previous_destination_fence,omitempty"`
	Abandoned        *Abandonment       `json:"abandoned_generation,omitempty"`
	Retirement       *Retirement        `json:"retirement,omitempty"`
	Fence            FenceAttestation   `json:"fence"`
	CredentialReview string             `json:"credential_review"`
	Issued           time.Time          `json:"issued"`
}

// SignedRestore carries the exact reserved grant signed by the offline issuer.
type SignedRestore struct {
	Grant     RestoreGrant `json:"grant"`
	Signature []byte       `json:"signature"`
}

// DecodeEnrollment reads a bounded enrollment envelope for subsequent pin verification.
func DecodeEnrollment(raw []byte) (SignedEnrollment, error) {
	var signed SignedEnrollment
	err := decode(raw, &signed)
	return signed, err
}

// DecodeRestoreRequest reads and checks the shape of a replacement request.
func DecodeRestoreRequest(raw []byte) (RestoreRequest, error) {
	var request RestoreRequest
	if err := decode(raw, &request); err != nil {
		return request, err
	}
	return request, request.Validate()
}

// DecodeSignedRestore reads a bounded grant envelope for subsequent pin verification.
func DecodeSignedRestore(raw []byte) (SignedRestore, error) {
	var signed SignedRestore
	err := decode(raw, &signed)
	return signed, err
}

// Validate checks the enrollment version, archive signer and stopped-source cut.
func (e Enrollment) Validate() error {
	if e.Version != 1 {
		return errors.New("unknown custody enrollment version")
	}
	if !hexDigest(e.BackupHub, 32) {
		return errors.New("custody enrollment must name the computer that will sign backups")
	}
	if _, err := publicKey(e.BackupSigner); err != nil {
		return err
	}
	return e.Source.validate()
}

// Validate checks a verified archive identity and replay boundary.
func (a Archive) Validate() error {
	if !hexDigest(a.Digest, 64) || !validHead(a.Serial, a.Head) || a.At.IsZero() || a.Serial == math.MaxUint64 ||
		a.Board == "" || len(a.Board) > 256 || strings.ContainsAny(a.Board, " \r\n\t\x00") {
		return errors.New("invalid verified archive identity or cut")
	}
	return nil
}

// Validate checks the proof fields of a replacement request.
func (r RestoreRequest) Validate() error {
	if r.Version != 1 || !hexDigest(r.Image, 64) || !hexDigest(r.KeyID, 64) ||
		!hexDigest(r.SourceFloor.Binding, 32) || !hexDigest(r.Installation, 32) ||
		!hexDigest(r.Challenge, 64) || !hexDigest(r.Machine, 32) {
		return errors.New("invalid protected restore request or destination enrollment")
	}
	if err := r.validateDestination(); err != nil {
		return err
	}
	if err := r.validateMode(); err != nil {
		return err
	}
	if r.Archive.Generation != r.SourceFloor.Number {
		return errors.New("archive generation must match the independently opened protection floor")
	}
	return r.Archive.Validate()
}

func (r RestoreRequest) validateDestination() error {
	if r.Host == "" || len(r.Host) > 256 || strings.ContainsAny(r.Host, " \r\n\t\x00") ||
		(!r.ReuseHost && !hexDigest(r.Host, 32)) {
		return errors.New("restore request must state the selected destination host ID")
	}
	if r.SuccessorSigner != "" {
		_, err := publicKey(r.SuccessorSigner)
		return err
	}
	return nil
}

func (r RestoreRequest) validateMode() error {
	switch {
	case r.Mode == "" && r.FormerMachine == "":
		return nil
	case r.Mode == SameComputerRebuild && r.FormerMachine == r.Machine:
		return nil // Machine was already checked as a nonempty fingerprint.
	default:
		return errors.New("same-computer rebuild requires the signed former and replacement machine fingerprints to match")
	}
}

// Validate requires a named operator and a reason for the former writer fence.
func (f FenceAttestation) Validate() error {
	if (f.Mode != "checked" && f.Mode != "named-attestation") || !validAttestation(f.Person, 256) ||
		!validAttestation(f.Reason, 1024) {
		return errors.New("record a checked fence or name the operator and reason for an ordinary dead-server attestation")
	}
	return nil
}

// Validate checks the exact generation increase, backup choice and attestations.
func (g RestoreGrant) Validate() error {
	if g.Version != 1 || g.Incident != OrdinaryLoss || g.Issued.IsZero() || !validAttestation(g.CredentialReview, 1024) ||
		!hexDigest(g.Floor.Binding, 32) || g.Floor.Number <= g.PriorNumber ||
		g.Floor.Number <= g.Request.SourceFloor.Number {
		return errors.New("invalid ordinary restore grant or incident generation")
	}
	if err := g.Request.Validate(); err != nil {
		return err
	}
	if err := g.checkArchiveChoice(); err != nil {
		return err
	}
	if err := g.checkRetirement(); err != nil {
		return err
	}
	return g.checkFencing()
}

func (g RestoreGrant) checkArchiveChoice() error {
	if err := g.Newest.Validate(); err != nil {
		return err
	}
	olderGeneration := g.Request.SuccessorSigner != "" && g.Request.Archive.Generation < g.PriorNumber
	older := g.Newest != g.Request.Archive || olderGeneration
	if g.Newest.Board != g.Request.Archive.Board || g.Newest.Generation > g.PriorNumber ||
		g.Request.Archive.Generation > g.Newest.Generation || g.AcceptOlder != older {
		return errors.New("the grant must record an explicit choice of an older archive")
	}
	return nil
}

func (g RestoreGrant) checkRetirement() error {
	if g.Request.Mode != SameComputerRebuild {
		if g.Retirement != nil {
			return errors.New("retirement attestation is only for a same-computer rebuild")
		}
		return nil
	}
	r := g.Retirement
	if r == nil || !validAttestation(r.Installation, 256) || g.Fence.Mode != "named-attestation" ||
		(r.Disposition != "permanently-fenced" && r.Disposition != "stopped-inaccessible") {
		return errors.New("same-computer rebuild requires a named attestation for the retired installation, " +
			"its writer and supervisor, with permanently-fenced or stopped-inaccessible disposition")
	}
	return nil
}

func (g RestoreGrant) checkFencing() error {
	if g.Abandoned != nil {
		if err := g.Abandoned.validateForHigherGrant(g); err != nil {
			return err
		}
		return g.Fence.Validate()
	}
	if g.PriorNumber != 0 && g.PreviousFence == nil {
		return errors.New("record the prior destination fence before issuing a new generation")
	}
	if g.PreviousFence != nil {
		if err := g.PreviousFence.Validate(); err != nil {
			return err
		}
	}
	return g.Fence.Validate()
}

func validAttestation(value string, max int) bool {
	return strings.TrimSpace(value) != "" && len(value) <= max && !strings.ContainsAny(value, "\r\n\x00")
}

// SignEnrollment signs the board enrollment with its independent custody key.
func SignEnrollment(e Enrollment, key ed25519.PrivateKey) (SignedEnrollment, error) {
	if err := e.Validate(); err != nil {
		return SignedEnrollment{}, err
	}
	sig, err := signArtifact(enrollmentDomain, e, key)
	return SignedEnrollment{Enrollment: e, Signature: sig}, err
}

// Verify authenticates this enrollment against the independently supplied pin.
func (s SignedEnrollment) Verify(pin string) error {
	if err := s.Enrollment.Validate(); err != nil {
		return err
	}
	return verifyArtifact(enrollmentDomain, s.Enrollment, s.Signature, pin)
}

// CheckTransferSize verifies the exact JSON size before a generation is
// reserved. Ed25519 signatures have a fixed base64-encoded length.
func (g RestoreGrant) CheckTransferSize() error {
	raw, err := json.Marshal(SignedRestore{Grant: g, Signature: make([]byte, ed25519.SignatureSize)})
	if err != nil {
		return err
	}
	if len(raw)+1 > TransferLimit {
		return errors.New("signed restore grant exceeds 8 KiB; shorten the attestations before issuing")
	}
	return nil
}

// SignRestore signs an offline grant after the issuer durably reserves it.
func SignRestore(g RestoreGrant, key ed25519.PrivateKey) (SignedRestore, error) {
	if err := g.Validate(); err != nil {
		return SignedRestore{}, err
	}
	if err := g.CheckTransferSize(); err != nil {
		return SignedRestore{}, err
	}
	sig, err := signArtifact(restoreDomain, g, key)
	return SignedRestore{Grant: g, Signature: sig}, err
}

// Verify authenticates the exact restore grant against the enrolled pin.
func (s SignedRestore) Verify(pin string) error {
	if err := s.Grant.Validate(); err != nil {
		return err
	}
	return verifyArtifact(restoreDomain, s.Grant, s.Signature, pin)
}

// Digest identifies an exact grant and signature across transfer formatting.
func (s SignedRestore) Digest() string {
	// Typed fields and bounded lengths make this the same representation as
	// the verified grant regardless of formatting of its transfer file.
	return artifactDigest(s)
}

func artifactDigest(artifact any) string {
	raw, _ := json.Marshal(artifact)
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func publicKey(pin string) (ed25519.PublicKey, error) {
	raw, err := base64.StdEncoding.Strict().DecodeString(pin)
	if err != nil || len(raw) != ed25519.PublicKeySize || base64.StdEncoding.EncodeToString(raw) != pin {
		return nil, errors.New("provide the independently verified Ed25519 public pin")
	}
	return ed25519.PublicKey(raw), nil
}

func signArtifact(domain string, v any, key ed25519.PrivateKey) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return ed25519.Sign(key, append([]byte(domain), raw...)), nil
}

func verifyArtifact(domain string, v any, sig []byte, pin string) error {
	key, err := publicKey(pin)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if !ed25519.Verify(key, append([]byte(domain), raw...), sig) {
		return fmt.Errorf("signed artifact does not match the pinned custodian (%s)", strings.TrimSpace(domain))
	}
	return nil
}
