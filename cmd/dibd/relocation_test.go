// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/agenxy/dibs/internal/hostidentity"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/supgang"
)

// oldHost is the Supgang id of the computer a board is copied FROM.
const oldHost = "0bd0c0ffee0bd0c0ffee0bd0c0ffee0bd0c0ffee0bd0c0ffee0bd0c0ffee0bd0"

func checkRelocation(dir string, relocate bool, board string) (bool, error) {
	apply, err := prepareRelocation(dir, relocate, board)
	if err != nil || apply == nil {
		return false, err
	}
	if err := apply(); err != nil {
		return false, err
	}
	return relocate, nil
}

// copiedBoard is a data directory as it arrives on a new computer: it
// remembers the old computer's Supgang id and was last served there.
func copiedBoard(t *testing.T, remembered string) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	if remembered != "" {
		supgang.RememberNodeID(dir, remembered)
	}
	restore := machineid.SetForTest("old-computer")
	writeMachine(dir, machineid.Fingerprint())
	restore()
	t.Cleanup(machineid.SetForTest("new-computer"))
	// Supgang absent here: the case where the old code adopted the
	// remembered id outright.
	old := supgang.Command
	supgang.Command = filepath.Join(dir, "no-supgang-here")
	t.Cleanup(func() { supgang.Command = old })
	return dir
}

// A board copied to another computer refuses to serve there until the move
// is declared, because otherwise it serves AS the computer it came from.
//
// Before this, a copied directory on a computer with no Supgang answer
// adopted the remembered id outright: the new hub stamped itself with the
// old machine's id, read every agent on the old machine as its own, and
// pointed its wake routes at threads on the other computer. Nothing said so.
func TestACopiedBoardDoesNotBecomeTheComputerItCameFrom(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("owner-private host binding is required")
	}
	dir := copiedBoard(t, oldHost)
	eng := engineNamed(t)
	if _, err := checkRelocation(dir, false, eng.NodeID()); !errors.Is(err, errMovedWithoutRelocate) {
		t.Fatalf("a board copied to another computer started without -relocate: %v", err)
	}
	if err := hostidentity.Bind(eng.NodeID(), "destination-fixture", []string{dir}); err != nil {
		t.Fatal(err)
	}

	moved, err := checkRelocation(dir, true, eng.NodeID())
	if err != nil || !moved {
		t.Fatalf("-relocate on a moved board: moved=%v err=%v", moved, err)
	}
	_, adopted := identifyHost(eng, dir)
	if eng.HostID() == oldHost {
		t.Fatal("the relocated hub serves under the id of the computer it left: that " +
			"computer's agents read as local here")
	}
	if slices.Contains(adopted.previous, oldHost) {
		t.Fatal("the relocated hub renames the old computer's rows to itself")
	}
	if err := checkHostIsNotDeparted(eng, dir); err != nil {
		t.Fatalf("a hub with an identity of its own was refused: %v", err)
	}
	if err := finishRelocation(dir, eng.HostID()); err != nil {
		t.Fatalf("complete the production startup transaction: %v", err)
	}

	// AND IT STAYS SO ACROSS A RESTART: the ids are departed, not just
	// forgotten, so a later adoption (Supgang answering, a bridge's
	// pending id) cannot alias them back.
	if _, err := checkRelocation(dir, false, eng.NodeID()); err != nil {
		t.Fatalf("the restart after a relocation was refused: %v", err)
	}
	again := adoptIdentity(engineNamed(t), dir, "fresh-supgang-id")
	if slices.Contains(again.previous, oldHost) {
		t.Fatal("after a restart the old computer's id is aliased to this one again")
	}
}

// When the computer a board left served under the ledger's own node id (it
// had no Supgang), that id travels with the ledger and cannot change, so the
// new computer must bring an identity of its own.
func TestARelocatedBoardNeedsAnIdentityOfItsOwn(t *testing.T) {
	dir := copiedBoard(t, "")
	eng := engineNamed(t)
	if moved, err := checkRelocation(dir, true, eng.NodeID()); moved || err == nil {
		t.Fatalf("a copied board with no destination proof should refuse: moved=%t err=%v", moved, err)
	}
	// A half-moved directory from the legacy startup still must not alias the
	// old computer. Model its durable departure before checking the guard.
	if err := writeLines(filepath.Join(dir, departedFile), []string{eng.NodeID()}); err != nil {
		t.Fatal(err)
	}
	_, _ = identifyHost(eng, dir)
	if err := checkHostIsNotDeparted(eng, dir); err == nil {
		t.Fatalf("the relocated hub serves under %s, the old computer's id", eng.HostID())
	}
	// Once Supgang names this computer, the ledger id is still the OLD
	// computer's, not a former name of this one: aliasing it would rename
	// every row the old computer's agents hold to here.
	supgang.RememberNodeID(dir, "fresh-supgang-id")
	eng = engineNamed(t)
	_, got := identifyHost(eng, dir)
	if slices.Contains(got.previous, boardNode) || slices.Contains(eng.SelfHostIDs(), boardNode) {
		t.Fatal("the old computer's ledger id is aliased to the computer the board moved to")
	}
}

// The first start of a build that records the computer is not a move, and
// -relocate on the computer a board never left is refused, because it would
// record this computer's own identity as departed.
func TestRelocationOnlyWhenTheBoardMoved(t *testing.T) {
	dir := t.TempDir()
	t.Cleanup(machineid.SetForTest("this-computer"))
	if moved, err := checkRelocation(dir, false, boardNode); moved || err != nil {
		t.Fatalf("first start: moved=%v err=%v", moved, err)
	}
	if _, err := os.Stat(filepath.Join(dir, machineFile)); err != nil {
		t.Fatalf("the first start did not record this computer: %v", err)
	}
	if _, err := checkRelocation(dir, true, boardNode); err == nil {
		t.Fatal("-relocate was accepted on the computer the board never left")
	}
	if ids := departedIDs(dir); len(ids) != 0 {
		t.Fatalf("a refused -relocate departed %v", ids)
	}
}
