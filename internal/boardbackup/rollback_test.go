// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
)

func TestUpgradeRollbackStagesColdCopyAndNamesTheDiscardedOperations(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("private local directory enforcement is unavailable")
	}
	dir, receipt, id := stoppedUpgradeFixture(t)
	receipt.PreviousID, receipt.PreviousCLI = strings.Repeat("a", 64), strings.Repeat("b", 64)
	store := UpgradeStore(dir)
	cut, err := SaveUpgradeCut(t.Context(), dir, store, receipt, func(string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	saved := receipt.Check.Cut
	chosen, actual, err := FindUpgradeCut(store, saved.Node, "")
	if err != nil || chosen != cut || actual.Check.Cut.Head != saved.Head {
		t.Fatalf("find verified cut: %s, %v", chosen, err)
	}
	current := appendRollbackFixture(t, dir, saved)
	loss, err := SummarizeRollback(dir, saved, current)
	if err != nil || loss.Unknown != 0 || loss.ByKind[string(core.OpRegister)] != 1 {
		t.Fatalf("loss summary: %+v, %v", loss, err)
	}
	stage := t.TempDir()
	if err := StageUpgradeRollback(t.Context(), cut, stage, saved); err != nil {
		t.Fatal(err)
	}
	replayed, box, err := Replay(stage, saved)
	if err != nil || replayed.Blobs[id] == nil || replayed.Agents["late-fixture"] != nil {
		t.Fatalf("the staged board did not replay its saved cut: %v", err)
	}
	if err := CheckBlobs(t.Context(), stage, box, replayed); err != nil {
		t.Fatal(err)
	}
	if err := CheckRestoreStart(cut, false); err == nil {
		t.Fatal("staging consumed the original cut fence")
	}
	if err := compactRollbackFixture(t, dir, current); err != nil {
		t.Fatal(err)
	}
	loss, err = SummarizeRollback(dir, saved, current)
	if err != nil || loss.Unknown != 1 || len(loss.ByKind) != 0 {
		t.Fatalf("compacted loss summary: %+v, %v", loss, err)
	}
	if _, err := SummarizeRollback(dir, saved, saved); err == nil {
		t.Fatal("a stale preview still matched the current head")
	}
	if err := QuarantineUpgradeBoard(dir, current); err != nil {
		t.Fatal(err)
	}
	if err := QuarantineUpgradeBoard(dir, current); err != nil {
		t.Fatal("quarantine marker cannot be recovered idempotently:", err)
	}
	if err := CheckRestoreStart(dir, true); err == nil {
		t.Fatal("quarantined board could become a second writer")
	}
	// Only the board put back at its selected cut can lose the marker.
	if err := QuarantineUpgradeBoard(stage, saved); err != nil {
		t.Fatal(err)
	}
	if err := FinishRollback(dir, saved); err == nil || CheckRestoreStart(dir, true) == nil {
		t.Fatal("rollback opened the newer quarantined board:", err)
	}
	if err := FinishRestore(stage); err == nil || CheckRestoreStart(stage, true) == nil {
		t.Fatal("an ordinary restore opened a quarantined board:", err)
	}
	if err := FinishRollback(stage, saved); err != nil {
		t.Fatal("the board put back at its selected cut stayed cold:", err)
	}
	if err := CheckRestoreStart(stage, false); err != nil {
		t.Fatal(err)
	}
	if err := FinishRollback(stage, saved); err != nil {
		t.Fatal("a repeated resume did not accept the finished board:", err)
	}
}

func TestUpgradeRollbackRecognizesADataOnlyStartupCut(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("private local directory enforcement is unavailable")
	}
	dir, receipt, _ := stoppedUpgradeFixture(t)
	cut, err := SaveStartupUpgradeCut(t.Context(), dir, "0.0.43", receipt.Check)
	if err != nil {
		t.Fatal(err)
	}
	path, data, err := FindUpgradeCut(UpgradeStore(dir), receipt.Check.Cut.Node, "")
	if err != nil {
		t.Fatal(err)
	}
	if path != cut || data.Previous != "" || data.PreviousVerified || data.PreviousVersion != "0.0.43" {
		t.Fatalf("lookup lost the distinction between a startup cut and a verified payload: %+v", data)
	}
}

func appendRollbackFixture(t *testing.T, dir string, saved Manifest) Manifest {
	t.Helper()
	_, box, err := Replay(dir, saved)
	if err != nil {
		t.Fatal(err)
	}
	l, err := ledger.Open(filepath.Join(dir, ledgerName), saved.Node, box)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	state := core.NewState(saved.Node, saved.Limits)
	if _, err := l.Replay(state); err != nil {
		t.Fatal(err)
	}
	now := saved.At.Add(time.Minute)
	op := &core.Op{Kind: core.OpRegister, Name: "late-fixture", NewToken: "late-fixture-token"}
	if _, _, err := state.Apply(op, now); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(state.Serial, now, op); err != nil {
		t.Fatal(err)
	}
	current := saved
	current.At, current.Serial, current.Head = now, state.Serial, l.HeadHash()
	return current
}

func compactRollbackFixture(t *testing.T, dir string, current Manifest) error {
	t.Helper()
	box, err := ledger.LoadKey(filepath.Join(dir, "key"))
	if err != nil {
		return err
	}
	l, err := ledger.Open(filepath.Join(dir, ledgerName), current.Node, box)
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()
	l.KeepHistory(time.Hour)
	_, err = l.Replay(core.NewState(current.Node, current.Limits))
	return err
}
