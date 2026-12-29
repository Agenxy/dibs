// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"strings"
)

func recoveryRestoreCommand(backup, name string) string {
	return "dibs recovery-cache --restore " + shellArg(backup) + " --name " + shellArg(name)
}

func restoreRecoveryCache(dir, path, backup, name string) (recoveryCacheReceipt, error) {
	backup = filepath.Clean(backup)
	if !filepath.IsAbs(backup) || filepath.Dir(backup) != dir ||
		!strings.HasPrefix(filepath.Base(backup), recoveryCacheBackupPrefix) {
		return recoveryCacheReceipt{}, errors.New("restore requires a private " +
			"recovery-cache-before-retirement copy beside this cache")
	}
	unlock, err := lockScopedNonceStore(filepath.Join(dir, nonceStore))
	if err != nil {
		return recoveryCacheReceipt{}, err
	}
	defer unlock()
	originalRaw, original, err := readRecoveryDocument(backup)
	if err != nil {
		return recoveryCacheReceipt{}, err
	}
	if originalRaw == nil {
		return recoveryCacheReceipt{}, errors.New("the private recovery copy is missing; current access is unchanged")
	}
	raw, current, err := readRecoveryDocument(path)
	if err != nil {
		return recoveryCacheReceipt{}, err
	}
	r := recoveryReceipt(raw, current)
	r.Name, r.CopySHA256 = name, recoveryDocumentHash(originalRaw)
	r.CopyIdentity, err = recoveryCopyIdentity(current, name, backup, r.CopySHA256)
	if err != nil {
		return r, err
	}
	// The copy is an inventory, not a whole-board rollback. Sweep/use rows
	// normally change and other names' expired credentials must not return.
	removed, _ := recoveryRetirementRows(original, name)
	next, added, err := restoreRetiredRows(current, original, removed)
	if err != nil {
		return r, err
	}
	r.AddedRows = added
	if added == 0 {
		return r, nil
	}
	replacement, err := json.Marshal(next)
	if err != nil {
		return r, err
	}
	if len(replacement) > scopedNonceWriteBudget {
		return r, errScopedNonceWriteBudget
	}
	if err := writeNonceDocument(path, replacement, true); err != nil {
		return r, err
	}
	r.Bytes = int64(len(replacement))
	r.ReplacementSHA256 = recoveryDocumentHash(replacement)
	r.Names = recoveryNameCounts(next)
	return r, nil
}

func recoveryCopyIdentity(current map[string]string, name, backup, hash string) (string, error) {
	marker, present, err := readRetiredRecoveryName(current, name)
	if err != nil {
		return "", err
	}
	if !present || marker.Backup != filepath.Base(backup) {
		return "not-recorded", nil
	}
	if marker.SHA256 != hash {
		return "", errors.New("restore refused: the private copy hash differs from this name's retirement marker; " +
			"keep the copy for review; current access is unchanged")
	}
	return "marker-verified", nil
}

func restoreRetiredRows(current, original map[string]string, removed map[string]bool) (map[string]string, int, error) {
	next := maps.Clone(current)
	added := 0
	for key := range removed {
		value := original[key]
		if now, exists := current[key]; exists {
			if now != value {
				return nil, 0, errors.New("restore refused: a retired row now has a different value; " +
					"current access and the private copy are unchanged")
			}
			continue
		}
		next[key] = value
		added++
	}
	return next, added, nil
}
