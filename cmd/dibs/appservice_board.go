// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/agenxy/dibs/internal/ledger"
)

// This is routing evidence, not a replay verdict: upgradeApp checks the actual
// candidate before writing a pin or selecting an owner. A missing or empty
// ledger is a first install only when there is no snapshot to load.
func (p *appServicePlan) hasExistingBoard() (bool, error) {
	file := filepath.Join(p.dir, "ledger.jsonl")
	info, err := os.Lstat(file)
	if errors.Is(err, os.ErrNotExist) {
		return p.hasBoardSnapshot()
	}
	if err != nil {
		return false, fmt.Errorf("cannot inspect board ledger: %w; "+
			"correct the path, then retry dibs configure --service", err)
	}
	if !info.Mode().IsRegular() {
		return false, errors.New("board ledger is not a regular file; " +
			"inspect it before retrying dibs configure --service; nothing was registered")
	}
	// Even a zero-byte ledger must be readable before first registration writes
	// anything. The candidate handles full replay validation on existing boards.
	f, err := os.Open(file) // #nosec G304 -- fixed ledger in the operator-selected board
	if err != nil {
		return false, fmt.Errorf("cannot read board ledger: %w; correct access, then retry dibs configure --service", err)
	}
	if err := f.Close(); err != nil {
		return false, fmt.Errorf("close board ledger inspection: %w", err)
	}
	if info.Size() > 0 {
		return true, nil
	}
	// Do not parse or decrypt here. Presence sends the snapshot through the
	// same candidate check as a nonempty ledger, including damaged snapshots.
	return p.hasBoardSnapshot()
}

func (p *appServicePlan) hasBoardSnapshot() (bool, error) {
	_, err := os.Lstat(filepath.Join(p.dir, ledger.SnapshotName))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("cannot inspect board snapshot: %w; "+
			"correct the path, then retry dibs configure --service", err)
	}
	return true, nil
}
