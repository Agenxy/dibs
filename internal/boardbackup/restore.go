// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"filippo.io/age"
	"github.com/agenxy/dibs/internal/incidentfloor"
	"github.com/agenxy/dibs/internal/localtransport"
)

// RestoreMarker keeps restored directories unservable until verified and
// explicitly promoted via the existing relocation transaction.
const RestoreMarker = "backup-restore.json"

type restoreGuard struct {
	State   string     `json:"state"`
	Cut     ReceiptCut `json:"cut"`
	Receipt *Receipt   `json:"receipt,omitempty"`
}

// Restore decrypts and strictly verifies a selected archive in a new,
// private board directory. It does not start a service.
func Restore(ctx context.Context, archive, key string, receipt Receipt, dir string) (Manifest, error) {
	enrollment, err := ReadEnrollment(filepath.Join(filepath.Dir(key), EnrollmentFile))
	if err != nil {
		return Manifest{}, fmt.Errorf("read trusted recovery enrollment beside the private key: %w", err)
	}
	if err := VerifyReceipt(receipt, enrollment.Signer); err != nil {
		return Manifest{}, err
	}
	ciphertext, err := os.Open(archive) // #nosec G304 -- operator-selected ciphertext archive
	if err != nil {
		return Manifest{}, err
	}
	defer func() { _ = ciphertext.Close() }()
	info, err := ciphertext.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != receipt.Bytes {
		return Manifest{}, errors.New("backup ciphertext length does not match its signed receipt")
	}
	keyBytes, err := localtransport.ReadPrivateFile(key)
	if err != nil {
		return Manifest{}, err
	}
	defer clear(keyBytes)
	identity, err := age.ParseHybridIdentity(strings.TrimSpace(string(keyBytes)))
	if err != nil {
		return Manifest{}, errors.New("restore requires a private age hybrid recovery key")
	}
	parent := filepath.Dir(dir)
	stage, err := os.MkdirTemp(parent, ".dibs-restore-")
	if err != nil {
		return Manifest{}, err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	cut, err := restoreToNewDirectory(ctx, ciphertext, identity, receipt, stage)
	if err != nil {
		return Manifest{}, err
	}
	if err := publishRestore(stage, dir); err != nil {
		return Manifest{}, err
	}
	return cut, SyncDir(parent)
}

func restoreToNewDirectory(
	ctx context.Context, src io.Reader, identity *age.HybridIdentity, receipt Receipt, dir string,
) (Manifest, error) {
	marker := filepath.Join(dir, RestoreMarker)
	if err := writeNewFile(marker, []byte(`{"state":"extracting"}`)); err != nil {
		return Manifest{}, err
	}
	if err := SyncDir(dir); err != nil {
		return Manifest{}, err
	}
	h := sha256.New()
	cut, err := decryptAndVerify(ctx, io.TeeReader(src, h), identity, dir)
	if err != nil {
		return Manifest{}, err
	}
	if hex.EncodeToString(h.Sum(nil)) != receipt.SHA256 || cut.Node != receipt.Cut.Node ||
		cut.Serial != receipt.Cut.Serial || cut.Head != receipt.Cut.Head || !cut.At.Equal(receipt.Cut.At) {
		return Manifest{}, errors.New("backup ciphertext or replay cut does not match its signed receipt")
	}
	data, err := json.Marshal(restoreGuard{State: "verified", Cut: receiptCut(cut), Receipt: &receipt})
	if err != nil {
		return Manifest{}, err
	}
	if err := writeNewFile(marker+".ready", data); err != nil {
		return Manifest{}, err
	}
	if err := os.Rename(marker+".ready", marker); err != nil {
		return Manifest{}, err
	}
	return cut, syncRestoreDirectories(dir)
}

func syncRestoreDirectories(dir string) error {
	// #nosec G703 -- the caller created this private staged restore directory.
	return filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		return SyncDir(path)
	})
}

// CheckRestoreCut compares promotion's replay with the already verified restore.
func CheckRestoreCut(dir, node string, serial uint64, head string) error {
	var guard restoreGuard
	err := readSmallJSON(filepath.Join(dir, RestoreMarker), 16<<10, &guard)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if guard.State != "verified" || guard.Cut.Node != node ||
		guard.Cut.Serial != serial || guard.Cut.Head != head {
		return errors.New("restored board no longer replays to the verified cut")
	}
	return nil
}

// CheckRestoreStart refuses ordinary or incomplete restored board starts.
// An explicit -relocate carries the existing operator fence attestation.
func CheckRestoreStart(dir string, relocate bool) error {
	var guard restoreGuard
	if err := readSmallJSON(filepath.Join(dir, RestoreMarker), 16<<10, &guard); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("cannot validate restored board: %w", err)
	}
	if guard.State == rekeyDataState {
		return errors.New("this copy contains re-encrypted board data only; " +
			"keep it cold and finish replacing authority before promotion (docs/HUB-MOVE.md)")
	}
	if guard.State != "verified" || guard.Cut.Node == "" {
		return errors.New("this backup restore is incomplete; extract into another new directory")
	}
	if !relocate {
		return errors.New("this restored board is cold: first fence the old writer, then start with dibd -relocate")
	}
	return nil
}

// FinishRestore removes a legacy cold-restore marker while the ordinary
// relocation marker still guards startup. Call under the board writer lock if
// the marker exists.
func FinishRestore(dir string) error {
	return clearColdMarker(dir, func(guard restoreGuard) error {
		if guard.State != "verified" || guard.Cut.Node == "" {
			return errors.New("only a verified legacy restore can clear its cold marker")
		}
		return nil
	})
}

// FinishRollback removes the quarantine marker from the board that a confirmed
// rollback put back. The marker must name exactly the saved cut the rollback
// selected, so neither the newer quarantined board nor a data-only copy can be
// started this way. Call under the board writer lock if the marker exists.
func FinishRollback(dir string, saved Manifest) error {
	return clearColdMarker(dir, func(guard restoreGuard) error {
		if guard.State != quarantinedState || guard.Cut.Node == "" || !sameReceiptCut(guard.Cut, receiptCut(saved)) {
			return errors.New("the restored board does not carry the rollback marker for its selected saved cut")
		}
		return nil
	})
}

func clearColdMarker(dir string, admit func(restoreGuard) error) error {
	path := filepath.Join(dir, RestoreMarker)
	var guard restoreGuard
	err := readSmallJSON(path, 16<<10, &guard)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := admit(guard); err != nil {
		return err
	}
	if err := incidentfloor.CheckLegacyFenceRemoval(dir); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	return SyncDir(dir)
}
