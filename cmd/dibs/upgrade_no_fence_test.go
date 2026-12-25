// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/boardbackup"
)

func TestStoppedNoNewReaderRequirementPreservesExistingCuts(t *testing.T) {
	home := cliIPCProfile(t)
	dir := filepath.Join(home, "board")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("DIBS_DIR", dir)
	t.Setenv("DIBS_ADDR", "127.0.0.1:1")
	store := boardbackup.UpgradeStore(dir)
	if err := os.Mkdir(store, 0o700); err != nil {
		t.Fatal(err)
	}
	cut, _ := rollbackChoiceFixture(t, store, "cut-existing", "old-paired-build", "choice-fixture")
	before, err := os.ReadFile(filepath.Join(cut, "upgrade-cut.json"))
	if err != nil {
		t.Fatal(err)
	}
	p := &plan{
		dir: dir, checked: "new-candidate", running: daemonState{addr: "127.0.0.1:1"},
		upgradeCheck: &boardbackup.UpgradeCheck{Build: "new-candidate", Cut: boardbackup.Manifest{Serial: 2}},
	}
	out, err := captureStdout(t, p.prepareReaderCut)
	if err != nil {
		t.Fatal(err)
	}
	if p.readerCut != nil || p.startupReaderCut {
		t.Fatal("no-new-reader update scheduled an unnecessary board copy")
	}
	if !strings.Contains(out, "no new reader requirement") || !strings.Contains(out, "no board copy") {
		t.Fatalf("no-copy decision was not explained: %s", out)
	}
	after, err := os.ReadFile(filepath.Join(cut, "upgrade-cut.json"))
	if err != nil || string(before) != string(after) {
		t.Fatal("existing paired cut changed:", err)
	}
	entries, err := os.ReadDir(store)
	if err != nil || len(entries) != 1 {
		t.Fatal("no-new-reader update added or removed a cut:", err)
	}
}
