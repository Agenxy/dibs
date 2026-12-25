// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/localtransport"
)

const maxRollbackChoices = 4

func (p *rollbackPreview) reportOtherPairedCuts() {
	store := filepath.Dir(p.cutDir)
	if err := localtransport.CheckDirectoryBoundary(store); err != nil {
		say("Other paired cuts could not be inspected: %v", err)
		return
	}
	entries, err := os.ReadDir(store)
	if err != nil {
		say("Other paired cuts could not be inspected: %v", err)
		return
	}
	listed := 0
	for _, entry := range slices.Backward(entries) {
		dir := filepath.Join(store, entry.Name())
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "cut-") || dir == p.cutDir {
			continue
		}
		cut, err := boardbackup.ReadUpgradeCut(dir)
		if err != nil || !cut.PreviousVerified || cut.Check.Cut.Node != p.cut.Check.Cut.Node {
			continue
		}
		if _, err := previousRollbackPayload(p.p.dir, dir, cut); err != nil {
			continue
		}
		if listed == 0 {
			say("Other paired cuts (selection re-verifies the saved board):")
		}
		say("  previous build %s: dibs upgrade --rollback %s", cut.PreviousVersion, rollbackCutArg(dir))
		listed++
		if listed == maxRollbackChoices {
			say("  Additional cuts may exist in %s; this preview lists at most %d.", store, maxRollbackChoices)
			return
		}
	}
}
