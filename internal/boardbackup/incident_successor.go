// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"cmp"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"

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
		signed, err = board.enrollSuccessor(enrollment, key)
		return err
	}, nil)
	if err != nil {
		return incidentfloor.SignedSuccessor{}, durable, err
	}
	return signed, durable, nil
}

func (b *custodyBoard) enrollSuccessor(
	enrollment incidentfloor.SuccessorEnrollment, key ed25519.PrivateKey,
) (incidentfloor.SignedSuccessor, error) {
	if len(b.Grants) == 0 {
		return incidentfloor.SignedSuccessor{}, errors.New("reserve an ordinary restore grant before enrolling the signer")
	}
	grant, err := incidentfloor.SignRestore(b.Grants[len(b.Grants)-1], key)
	if err != nil {
		return incidentfloor.SignedSuccessor{}, err
	}
	if err := enrollment.Ready.VerifyGrant(grant); err != nil {
		return incidentfloor.SignedSuccessor{}, err
	}
	signed, err := incidentfloor.SignSuccessor(enrollment, key)
	if err != nil {
		return incidentfloor.SignedSuccessor{}, err
	}
	r := enrollment.Ready.Receipt
	if prior := b.successor(r.Floor.Number); prior != nil {
		if slices.Equal(prior.Signature, signed.Signature) {
			return *prior, nil
		}
		return incidentfloor.SignedSuccessor{}, errors.New("this generation already has an enrollment; " +
			"retry the exact ready receipt and operator attestation")
	}
	if b.hasSigner(r.Signer) {
		return incidentfloor.SignedSuccessor{}, errors.New("backup signer was already enrolled for this board; " +
			"prepare the replacement with a fresh signer")
	}
	b.Successors = append(b.Successors, signed)
	return signed, nil
}

func (b *custodyBoard) successor(generation uint64) *incidentfloor.SignedSuccessor {
	i, found := slices.BinarySearchFunc(b.Successors, generation, func(s incidentfloor.SignedSuccessor, n uint64) int {
		return cmp.Compare(s.Enrollment.Ready.Receipt.Floor.Number, n)
	})
	if !found {
		return nil
	}
	return &b.Successors[i]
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
	var previous uint64
	for _, enrollment := range b.Successors {
		r := enrollment.Enrollment.Ready.Receipt
		generation := r.Floor.Number
		if generation <= previous || generation > uint64(len(b.Grants)) || seen[r.Signer] {
			return errors.New("custody history has a conflicting successor generation or signing key")
		}
		if err := enrollment.Verify(pin); err != nil {
			return err
		}
		signed, err := incidentfloor.SignRestore(b.Grants[generation-1], key)
		if err != nil {
			return err
		}
		if err := enrollment.Enrollment.Ready.VerifyGrant(signed); err != nil {
			return err
		}
		previous, seen[r.Signer] = generation, true
	}
	return nil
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
