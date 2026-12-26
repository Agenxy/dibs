// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package incidentfloor

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
)

func TestLegacyFenceRemovalChecksJournalOnAllPlatforms(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	journal, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"), "fixture", box)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckLegacyFenceRemoval(dir); err != nil {
		_ = journal.Close()
		t.Fatalf("verified legacy journal was refused: %v", err)
	}
	op := &core.Op{Kind: core.OpRecordIncidentFloor}
	if err := errors.Join(journal.Append(1, time.Now(), op), journal.Close()); err != nil {
		t.Fatal(err)
	}
	if err := CheckLegacyFenceRemoval(dir); err == nil || !strings.Contains(err.Error(), "signed custodian recovery") {
		t.Fatalf("protected journal was not identified: %v", err)
	}
}

func TestLegacyMaintenanceRefusesInvalidHome(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", "relative")
	t.Setenv("USERPROFILE", "relative")
	if err := RequireMode(dir, false); err != nil {
		t.Fatalf("ordinary legacy startup must still work: %v", err)
	}
	if err := CheckLegacyFenceRemoval(dir); err == nil || !strings.Contains(err.Error(), "absolute server home") {
		t.Fatalf("maintenance did not refuse an invalid home: %v", err)
	}
}
