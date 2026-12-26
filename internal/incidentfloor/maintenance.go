// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package incidentfloor

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
)

// CheckLegacyFenceRemoval permits old maintenance commands only on a
// verifiably legacy board. It does not consider absence of the outside floor
// to be evidence that a board is legacy. Startup calls this once before it
// creates files, then calls it again under the writer lock before changing
// the board or its host authority.
func CheckLegacyFenceRemoval(dir string) error {
	if err := checkOutsideForFenceRemoval(dir); err != nil {
		return err
	}
	keyPath := filepath.Join(dir, "key")
	ledgerPath := filepath.Join(dir, "ledger.jsonl")
	if localtransport.Supported() {
		for _, path := range []string{keyPath, ledgerPath} {
			if err := localtransport.PrivateFile(path, false); err != nil {
				return err
			}
		}
		if err := localtransport.PrivateFile(filepath.Join(dir, ledger.SnapshotName), true); err != nil {
			return err
		}
	}
	box, err := ledger.LoadKey(keyPath)
	if err != nil {
		return err
	}
	marked, err := ledger.HasIncidentHistory(ledgerPath, box)
	if err != nil {
		return fmt.Errorf("cannot determine protected ledger history; keep the fence in place: %w", err)
	}
	if marked {
		return errors.New("protected board cannot clear its fence without signed custodian recovery")
	}
	return nil
}

func checkOutsideForFenceRemoval(dir string) error {
	store, err := ForProfile(dir)
	if errors.Is(err, errStoreInsideBoard) {
		return nil // a legacy container may keep the board at HOME
	}
	if err != nil {
		return fmt.Errorf("cannot determine outside incident authority: %w", err)
	}
	exists, err := store.Exists()
	if err != nil {
		return fmt.Errorf("cannot determine outside incident authority: %w", err)
	}
	if exists {
		return errors.New("protected profile cannot clear its fence without signed custodian recovery")
	}
	return nil
}
