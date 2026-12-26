// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"sort"

	"github.com/agenxy/dibs/internal/incidentfloor"
)

// EnrollIncidentSuccessor records the latest grant's successor exactly once.
// It returns the certificate only after the custody checkpoint is durable.
func EnrollIncidentSuccessor(
	dir, checkpoint string, enrollment incidentfloor.SuccessorEnrollment,
) (incidentfloor.SignedSuccessor, string, error) {
	var signed incidentfloor.SignedSuccessor
	durable, err := withCustodian(dir, func(state *custodyState) error {
		if err := state.requireCheckpoint(checkpoint); err != nil {
			return err
		}
		board, err := state.board(enrollment.Ready.Receipt.Cut.Board)
		if err != nil {
			return err
		}
		key := ed25519.NewKeyFromSeed(state.Seed)
		defer clear(key)
		signed, err = board.enrollSuccessor(enrollment, checkpoint, key)
		return err
	}, nil)
	if err != nil {
		return incidentfloor.SignedSuccessor{}, durable, err
	}
	return signed, durable, nil
}

func (b *custodyBoard) enrollSuccessor(
	enrollment incidentfloor.SuccessorEnrollment, checkpoint string, key ed25519.PrivateKey,
) (incidentfloor.SignedSuccessor, error) {
	if len(b.Grants) == 0 {
		return incidentfloor.SignedSuccessor{}, errors.New("reserve an ordinary restore grant before enrolling the signer")
	}
	if b.abandoned(enrollment.Ready.Receipt.Floor.Number) != nil {
		return incidentfloor.SignedSuccessor{}, errors.New(
			"this generation was abandoned; enroll the current replacement instead")
	}
	grant, err := incidentfloor.SignRestore(b.Grants[len(b.Grants)-1], key)
	if err != nil {
		return incidentfloor.SignedSuccessor{}, err
	}
	if err := enrollment.Ready.VerifyGrant(grant); err != nil {
		return incidentfloor.SignedSuccessor{}, err
	}
	r := enrollment.Ready.Receipt
	if prior := b.successor(r.Floor.Number); prior != nil {
		return b.enrollSuccessorAgain(enrollment, *prior, checkpoint, key)
	}
	if enrollment.AcceptUncertainLineage || enrollment.PreviousReady != "" || enrollment.PreviousCheckpoint != "" {
		return incidentfloor.SignedSuccessor{}, errors.New("enroll the successor signer before attempting renewal")
	}
	if b.hasSigner(r.Signer) {
		return incidentfloor.SignedSuccessor{}, errors.New("backup signer was already enrolled for this board; " +
			"prepare the replacement with a fresh signer")
	}
	return b.appendSuccessor(enrollment, key)
}

func (b *custodyBoard) enrollSuccessorAgain(
	enrollment incidentfloor.SuccessorEnrollment, prior incidentfloor.SignedSuccessor,
	checkpoint string, key ed25519.PrivateKey,
) (incidentfloor.SignedSuccessor, error) {
	previous := prior.Enrollment
	if enrollment.Ready.Fingerprint() == previous.Ready.Fingerprint() {
		enrollment.PreviousReady = previous.PreviousReady
		enrollment.PreviousCheckpoint = previous.PreviousCheckpoint
		retry, err := incidentfloor.SignSuccessor(enrollment, key)
		if err == nil && slices.Equal(prior.Signature, retry.Signature) {
			return prior, nil
		}
		return incidentfloor.SignedSuccessor{}, errors.New("this generation already has an enrollment; " +
			"retry the exact receipt, operator and renewal acknowledgement")
	}
	if !enrollment.AcceptUncertainLineage {
		return incidentfloor.SignedSuccessor{}, errors.New("this generation already has an enrollment; " +
			"use --renew-accept-uncertain-lineage with a fresh receipt and compared fingerprint")
	}
	enrollment.PreviousReady = previous.Ready.Fingerprint()
	enrollment.PreviousCheckpoint = checkpoint
	if err := enrollment.VerifyRenewal(previous); err != nil {
		return incidentfloor.SignedSuccessor{}, err
	}
	if err := b.checkRenewalArchives(enrollment.Ready.Receipt); err != nil {
		return incidentfloor.SignedSuccessor{}, err
	}
	return b.appendSuccessor(enrollment, key)
}

func (b *custodyBoard) checkRenewalArchives(ready incidentfloor.ReadyReceipt) error {
	for _, archive := range b.Archives {
		if archive.Generation == ready.Floor.Number &&
			(archive.Serial > ready.Cut.Serial || (archive.Serial == ready.Cut.Serial && archive.Head != ready.Cut.Head)) {
			return errors.New("renewal conflicts with a recorded archive at or beyond this cut; " +
				"reconcile the board and custody history")
		}
	}
	return nil
}

func (b *custodyBoard) appendSuccessor(
	e incidentfloor.SuccessorEnrollment, key ed25519.PrivateKey,
) (incidentfloor.SignedSuccessor, error) {
	signed, err := incidentfloor.SignSuccessor(e, key)
	if err == nil {
		b.Successors = append(b.Successors, signed)
	}
	return signed, err
}

func (b *custodyBoard) successor(generation uint64) *incidentfloor.SignedSuccessor {
	end := sort.Search(len(b.Successors), func(i int) bool {
		return b.Successors[i].Enrollment.Ready.Receipt.Floor.Number > generation
	})
	if end == 0 || b.Successors[end-1].Enrollment.Ready.Receipt.Floor.Number != generation {
		return nil
	}
	return &b.Successors[end-1]
}

func (b *custodyBoard) hasSigner(pin string) bool {
	if pin == b.Enrollment.BackupSigner {
		return true
	}
	return slices.ContainsFunc(b.Successors, func(s incidentfloor.SignedSuccessor) bool {
		return s.Enrollment.Ready.Receipt.Signer == pin
	})
}

func (b *custodyBoard) backupAuthority(generation uint64) (pin, machine string, err error) {
	if generation == 0 {
		return b.Enrollment.BackupSigner, b.Enrollment.BackupHub, nil
	}
	if enrolled := b.successor(generation); enrolled != nil {
		r := enrolled.Enrollment.Ready.Receipt
		return r.Signer, r.Cut.Machine, nil
	}
	return "", "", errors.New("no enrolled backup signer for this generation")
}

func (b *custodyBoard) receiptGeneration(receipt Receipt) (uint64, error) {
	firstErr := VerifyReceipt(receipt, b.Enrollment.BackupSigner)
	if firstErr == nil {
		return 0, nil
	}
	for _, successor := range b.Successors {
		r := successor.Enrollment.Ready.Receipt
		if VerifyReceipt(receipt, r.Signer) == nil {
			return r.Floor.Number, nil
		}
	}
	return 0, fmt.Errorf("receipt does not verify under any enrolled backup signer for this board: %w", firstErr)
}

func (b *custodyBoard) checkSuccessorHistory(seed []byte) error {
	key := ed25519.NewKeyFromSeed(seed)
	defer clear(key)
	pin := base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
	seen := map[string]bool{b.Enrollment.BackupSigner: true}
	var previous incidentfloor.SuccessorEnrollment
	for _, signed := range b.Successors {
		enrollment := signed.Enrollment
		r := enrollment.Ready.Receipt
		generation := r.Floor.Number
		if generation == 0 || generation < previous.Ready.Receipt.Floor.Number || generation > uint64(len(b.Grants)) {
			return errors.New("custody history has an invalid successor generation")
		}
		if err := signed.Verify(pin); err != nil {
			return err
		}
		if err := b.checkSuccessorSequence(enrollment, previous, seen[r.Signer], key); err != nil {
			return err
		}
		previous, seen[r.Signer] = enrollment, true
	}
	return nil
}

func (b *custodyBoard) checkSuccessorSequence(
	current, previous incidentfloor.SuccessorEnrollment, seen bool, key ed25519.PrivateKey,
) error {
	generation := current.Ready.Receipt.Floor.Number
	if generation == previous.Ready.Receipt.Floor.Number {
		return current.VerifyRenewal(previous)
	}
	if seen || current.AcceptUncertainLineage {
		return errors.New("custody history assigns a used key or renewal to a new generation")
	}
	grant, err := incidentfloor.SignRestore(b.Grants[generation-1], key)
	if err != nil {
		return err
	}
	return current.Ready.VerifyGrant(grant)
}

func (b *custodyBoard) olderLineageNote(selected incidentfloor.Archive) string {
	generation := b.highWater()
	if selected.Generation >= generation {
		return ""
	}
	for generation > selected.Generation {
		parent := b.Grants[generation-1].Request.Archive
		switch {
		case parent.Generation == selected.Generation && selected.Serial > parent.Serial:
			return fmt.Sprintf("Writes in generation %d after serial %d are outside the latest authorized restore lineage.",
				selected.Generation, parent.Serial)
		case parent.Generation < selected.Generation:
			return fmt.Sprintf("Generation %d is outside the latest authorized restore lineage.", selected.Generation)
		}
		generation = parent.Generation
	}
	return ""
}
