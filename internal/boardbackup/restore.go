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
	"github.com/agenxy/dibs/internal/localtransport"
)

// RestoreMarker keeps restored directories unservable until verified and
// explicitly promoted via the existing relocation transaction.
const RestoreMarker = "backup-restore.json"

type restoreGuard struct {
	State string   `json:"state"`
	Cut   Manifest `json:"cut"`
}

// Restore decrypts and strictly verifies a selected archive in a new,
// private board directory. It does not start a service.
func Restore(ctx context.Context, archive, key, digest, dir string) (Manifest, error) {
	decoded, err := hex.DecodeString(digest)
	if err != nil || len(decoded) != sha256.Size {
		return Manifest{}, errors.New("restore requires the SHA-256 from the verified backup receipt")
	}
	ciphertext, err := os.Open(archive) // #nosec G304 -- operator-selected ciphertext archive
	if err != nil {
		return Manifest{}, err
	}
	defer func() { _ = ciphertext.Close() }()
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
	cut, err := restoreToNewDirectory(ctx, ciphertext, identity, strings.ToLower(digest), stage)
	if err != nil {
		return Manifest{}, err
	}
	if err := publishRestore(stage, dir); err != nil {
		return Manifest{}, err
	}
	return cut, SyncDir(parent)
}

func restoreToNewDirectory(
	ctx context.Context, src io.Reader, identity *age.HybridIdentity, digest, dir string,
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
	if hex.EncodeToString(h.Sum(nil)) != digest {
		return Manifest{}, errors.New("backup ciphertext SHA-256 does not match its receipt")
	}
	data, err := json.Marshal(restoreGuard{State: "verified", Cut: cut})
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
	if guard.State != "verified" || guard.Cut.Version != 1 || guard.Cut.Node == "" {
		return errors.New("this backup restore is incomplete; extract into another new directory")
	}
	if !relocate {
		return errors.New("this restored board is cold: first fence the old writer, then start with dibd -relocate")
	}
	return nil
}

// FinishRestore removes the cold-restore marker while the ordinary durable
// relocation marker still guards startup.
func FinishRestore(dir string) error {
	err := os.Remove(filepath.Join(dir, RestoreMarker))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return SyncDir(dir)
}
