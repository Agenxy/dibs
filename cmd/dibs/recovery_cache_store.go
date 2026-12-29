// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"

	"github.com/agenxy/dibs/internal/localtransport"
)

func readRecoveryDocument(path string) ([]byte, map[string]string, error) {
	raw, err := localtransport.ReadPrivateSingleFile(path)
	if os.IsNotExist(err) {
		return nil, map[string]string{}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	all := map[string]string{}
	if err := walkRecoveryDocument(bytes.NewReader(raw), func(key, value string) { all[key] = value }); err != nil {
		return nil, nil, err
	}
	return raw, all, nil
}

func recoveryDocumentHash(raw []byte) string { return fmt.Sprintf("%x", sha256.Sum256(raw)) }

func recoveryReceipt(raw []byte, all map[string]string) recoveryCacheReceipt {
	return recoveryCacheReceipt{
		Bytes: int64(len(raw)), Limit: scopedNonceWriteBudget, Names: recoveryNameCounts(all),
		OriginalSHA256: recoveryDocumentHash(raw), OlderBridgeWarning: recoveryOldBridgeWarning,
	}
}

func reportRecoveryCache(dir, path string) (recoveryCacheReceipt, error) {
	raw, all, err := readRecoveryDocument(path)
	if err != nil {
		return recoveryCacheReceipt{}, err
	}
	r := recoveryReceipt(raw, all)
	if status, err := readRecoveryBoardStatus(dir, ""); err == nil {
		r.OlderBridges = status.OlderBridges
	}
	return r, nil
}

// The entire inventory/copy/replacement shares the old writers' lock. A
// preview is never a deletion plan. Unknown bytes cannot be replaced by {}.
func retireRecoveryCache(dir, path string, o recoveryCacheOptions) (recoveryCacheReceipt, error) {
	unlock, err := lockScopedNonceStore(filepath.Join(dir, nonceStore))
	if err != nil {
		return recoveryCacheReceipt{}, err
	}
	defer unlock()
	raw, all, err := readRecoveryDocument(path)
	if err != nil {
		return recoveryCacheReceipt{}, err
	}
	r := recoveryReceipt(raw, all)
	r.Name = o.retire
	remove, scopes := recoveryRetirementRows(all, o.retire)
	if err := checkExistingRetirement(all, o.retire); err != nil {
		return r, err
	}
	if err := authorizeRecoveryRetirement(dir, o, &r); err != nil {
		return r, err
	}
	if len(remove) == 0 {
		return r, nil
	}
	next, retained, err := retireRecoveryRows(all, remove)
	if err != nil {
		return r, err
	}
	backup, err := copyRecoveryDocument(dir, raw)
	if err != nil {
		return r, err
	}
	r.Backup = backup
	r.RestoreCommand = recoveryRestoreCommand(backup, o.retire)
	// The operator can recover even if the process dies in the next write.
	fmt.Fprintf(os.Stderr, "Private recovery copy: %s\nRestore: %s\n", backup, r.RestoreCommand)
	marker := retiredRecoveryName{Name: o.retire, Backup: filepath.Base(backup), SHA256: r.OriginalSHA256}
	encoded, _ := json.Marshal(marker)
	if _, exists := all[retiredNamePrefix+o.retire]; !exists {
		next[retiredNamePrefix+o.retire] = string(encoded)
	}
	replacement, err := json.Marshal(next)
	if err != nil {
		return r, err
	}
	if len(replacement) > scopedNonceWriteBudget {
		return r, errScopedNonceWriteBudget
	}
	if err := writeNonceDocument(path, replacement, true); err != nil {
		return r, fmt.Errorf("cache replacement did not finish: %w; private copy remains at %s; %s",
			err, backup, r.RestoreCommand)
	}
	r.Bytes = int64(len(replacement))
	r.RemovedRows = len(remove)
	r.RemovedScopes = len(scopes)
	r.RetainedValues = retained
	r.ReplacementSHA256 = recoveryDocumentHash(replacement)
	r.Names = recoveryNameCounts(next)
	return r, nil
}

func retireRecoveryRows(all map[string]string, remove map[string]bool) (map[string]string, int, error) {
	next := maps.Clone(all)
	values := map[string]bool{}
	for key := range remove {
		values[all[key]] = true
		delete(next, key)
	}
	retained := 0
	for value := range values {
		key := retainedNoncePrefix + fmtNonceDigest(value)
		if current, exists := next[key]; exists {
			if current != value {
				return nil, 0, errors.New("a retained-value key is occupied by a different value; nothing was retired")
			}
			continue
		}
		next[key] = value
		retained++
	}
	return next, retained, nil
}

func copyRecoveryDocument(dir string, raw []byte) (string, error) {
	file, err := os.CreateTemp(dir, recoveryCacheBackupPrefix+"*.json")
	if err != nil {
		return "", err
	}
	path := file.Name()
	// No defer Remove: even an incomplete recovery copy is never program-deleted.
	_, writeErr := file.Write(raw)
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return "", fmt.Errorf("private copy not verified at %s: %w", path, err)
	}
	if err := verifyRecoveryCopy(path, raw); err != nil {
		return "", err
	}
	if err := syncNonceDirectory(path); err != nil {
		return "", err
	}
	return path, nil
}

func verifyRecoveryCopy(path string, raw []byte) error {
	file, info, err := localtransport.OpenPrivateSingleFile(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	if info.Mode().Perm() != 0o600 {
		return errors.New("private recovery copy must have mode0600")
	}
	hash := sha256.New()
	n, err := io.Copy(hash, file)
	if err != nil {
		return err
	}
	expected := sha256.Sum256(raw)
	if n != int64(len(raw)) || !bytes.Equal(hash.Sum(nil), expected[:]) {
		return errors.New("private recovery copy verification failed; original cache was not replaced")
	}
	return nil
}
