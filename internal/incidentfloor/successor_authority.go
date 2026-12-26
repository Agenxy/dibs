// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package incidentfloor

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/hostidentity"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
)

// BackupSigningKeyFile contains the current hub's private backup signing seed.
const BackupSigningKeyFile = "backup-signing.key"

func (s Store) successorSeedPath() string { return s.path + ".successor-seed" }

func (s Store) prepareSuccessorSeed() (string, error) {
	path := s.successorSeedPath()
	seed, err := readSuccessorSeed(path)
	if errors.Is(err, os.ErrNotExist) {
		seed = make([]byte, ed25519.SeedSize)
		if _, err = rand.Read(seed); err == nil {
			err = publishFile(s.dir, filepath.Base(path), seed, false)
		}
	}
	defer clear(seed)
	if err != nil {
		return "", err
	}
	return successorPin(seed), nil
}

func readSuccessorSeed(path string) ([]byte, error) {
	seed, err := localtransport.ReadPrivateSingleFile(path)
	if err != nil {
		return nil, err
	}
	if len(seed) != ed25519.SeedSize {
		clear(seed)
		return nil, errors.New("invalid private successor signer seed")
	}
	return seed, nil
}

func successorPin(seed []byte) string {
	key := ed25519.NewKeyFromSeed(seed)
	defer clear(key)
	return base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
}

// InstallSuccessorSeed puts the grant-bound seed in the still-private stage.
// The digest of the published output includes the resulting file.
func (t *RestoreTransaction) InstallSuccessorSeed(stage string) error {
	pin := t.signed.Grant.Request.SuccessorSigner
	if pin == "" {
		return nil // an exact retry of a legacy grant has no signer to install
	}
	seed, err := readSuccessorSeed(t.store.successorSeedPath())
	if err != nil {
		return err
	}
	defer clear(seed)
	if successorPin(seed) != pin {
		return errors.New("private successor signer does not match the signed grant")
	}
	return publishFile(stage, BackupSigningKeyFile, seed, false)
}

func (t *RestoreTransaction) finishSuccessorSeed(dir string) error {
	pin := t.signed.Grant.Request.SuccessorSigner
	if pin == "" {
		return nil
	}
	seed, err := readSuccessorSeed(filepath.Join(dir, BackupSigningKeyFile))
	if err != nil {
		return err
	}
	defer clear(seed)
	if successorPin(seed) != pin {
		return errors.New("published backup signer does not match the signed grant")
	}
	// Publication is durable now. A crash before ready retries against the
	// published directory and does not need the preparation copy of the seed.
	if err := os.Remove(t.store.successorSeedPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDirectory(t.store.dir)
}

func validateInstalledSuccessor(rec Record) error {
	r := rec.Recovery
	if r.Successor == nil {
		return nil
	}
	if rec.Phase != ready || r.Successor.Verify(rec.Custody.Pin) != nil ||
		!r.Successor.Enrollment.Ready.Receipt.matches(r.Request, rec.Floor, r.GrantDigest) {
		return errors.New("invalid outside successor signer enrollment")
	}
	return nil
}

// InspectSuccessorReady signs only after reading the committed outside
// authority and measuring the actual stopped replacement under its writer lock.
func InspectSuccessorReady(dir string, limits core.Limits) (SignedReady, error) {
	s, err := ForProfile(dir)
	if err != nil {
		return SignedReady{}, err
	}
	rec, err := s.Load()
	if err != nil {
		return SignedReady{}, err
	}
	receipt, seed, err := observeSuccessor(s, rec, limits)
	if err != nil {
		return SignedReady{}, err
	}
	defer clear(seed)
	key := ed25519.NewKeyFromSeed(seed)
	defer clear(key)
	sig, err := signArtifact(readyDomain, receipt, key)
	return SignedReady{Receipt: receipt, Signature: sig}, err
}

func observeSuccessor(s Store, rec Record, limits core.Limits) (ReadyReceipt, []byte, error) {
	if rec.Phase != ready || rec.Recovery == nil || rec.Recovery.Request.SuccessorSigner == "" {
		return ReadyReceipt{}, nil, errors.New(
			"complete the exact signed protected restore on the replacement before issuing a ready receipt")
	}
	req := rec.Recovery.Request
	cut, err := observeCut(s.profile, limits, 0)
	if err != nil {
		return ReadyReceipt{}, nil, err
	}
	receipt := ReadyReceipt{
		Version: 1, Cut: cut.Cut, Floor: rec.Floor, GrantDigest: rec.Recovery.GrantDigest,
		Installation: req.Installation, Host: req.Host, Signer: req.SuccessorSigner,
	}
	if cut.floor == nil || *cut.floor != rec.Floor || rec.Machine != machineid.Fingerprint() ||
		!receipt.matches(req, rec.Floor, rec.Recovery.GrantDigest) {
		return ReadyReceipt{}, nil, errors.New("stopped board does not match its committed replacement authority")
	}
	if err := cut.validate(); err != nil {
		return ReadyReceipt{}, nil, err
	}
	host, err := hostidentity.Bound(rec.Board)
	if err != nil {
		return ReadyReceipt{}, nil, err
	}
	if host != receipt.Host {
		return ReadyReceipt{}, nil, errors.New("replacement host binding does not match the committed grant")
	}
	seed, err := readSuccessorSeed(filepath.Join(s.profile, BackupSigningKeyFile))
	if err != nil {
		return ReadyReceipt{}, nil, err
	}
	if successorPin(seed) != receipt.Signer {
		clear(seed)
		return ReadyReceipt{}, nil, errors.New("replacement backup signer does not match the committed grant")
	}
	return receipt, seed, nil
}

// InstallSuccessor enrolls the exact stopped replacement. If it advances
// before installation, the custodian must certify a fresh observed cut.
func InstallSuccessor(dir string, limits core.Limits, signed SignedSuccessor) error {
	s, err := ForProfile(dir)
	if err != nil {
		return err
	}
	// Restore completion locks outside authority before attempting this
	// board's non-blocking writer lock. This lock also serializes enrollment.
	unlock, err := s.lockRestore()
	if err != nil {
		return err
	}
	defer unlock()
	rec, err := s.Load()
	if err != nil {
		return err
	}
	if rec.Custody == nil {
		return errors.New("complete a protected restore with enrolled custody before installing its successor certificate")
	}
	if err := signed.Verify(rec.Custody.Pin); err != nil {
		return err
	}
	receipt, seed, err := observeSuccessor(s, rec, limits)
	clear(seed)
	if err != nil {
		return err
	}
	current := rec.Recovery.Successor
	if current != nil && artifactDigest(current) == artifactDigest(signed) {
		return nil
	}
	certified := signed.Enrollment.Ready.Receipt
	// The independently replayed serial and head fix the exact ledger cut.
	// Compaction of that same history may replace its derived snapshot.
	receipt.Cut.Snapshot = certified.Cut.Snapshot
	if receipt != certified {
		return errors.New("successor certificate does not match the stopped cut; keep the replacement stopped, " +
			"export a new ready receipt with -incident-successor-ready and renew it with the offline custodian")
	}
	if current != nil {
		// The issuer may have certified intervening receipts. The signed
		// latest certificate must keep the same identity and advance the cut.
		if !signed.Enrollment.AcceptUncertainLineage ||
			!signed.Enrollment.Ready.Receipt.follows(current.Enrollment.Ready.Receipt) {
			return errors.New("this generation already has a successor signer enrollment; use a newer signed renewal")
		}
	}
	rec.Recovery.Successor = &signed
	return s.write(rec, true)
}
