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

func TestPairedReaderCutVerifiesBranchBuiltPreviousAndRollsBack(t *testing.T) {
	home := cliIPCProfile(t)
	dir := filepath.Join(home, "board")
	previous, current := filepath.Join(home, "previous"), filepath.Join(home, "current")
	for _, path := range []string{dir, previous, current} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"dibs", "dibd"} {
		source := "."
		if name == "dibd" {
			source = "../dibd"
		}
		buildCLIFixture(t, filepath.Join(previous, name), source,
			"-ldflags=-X github.com/agenxy/dibs/internal/build.Version=0.0.16")
	}
	buildCLIFixture(t, filepath.Join(current, "dibd"), "../dibd",
		"-ldflags=-X github.com/agenxy/dibs/internal/build.Version=0.0.17")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex"))
	t.Setenv("DIBS_DIR", dir)
	t.Setenv("DIBS_ADDR", "127.0.0.1:1")
	t.Setenv("PATH", current+string(os.PathListSeparator)+os.Getenv("PATH"))
	seedOfflineUpgradeBoard(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "local.secret"), []byte(strings.Repeat("a", 64)), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &plan{dir: dir, installed: filepath.Join(current, "dibd")}
	if err := p.proveReplacement(); err != nil {
		t.Fatal("setup: real candidate check:", err)
	}
	if p.upgradeCheck == nil || len(p.upgradeCheck.Missing) == 0 {
		t.Fatal("setup: real unfenced board did not require a reader cut")
	}
	p.readerCut = &upgradeFenceCut{
		store: boardbackup.UpgradeStore(dir), previous: previous, version: "0.0.16", retainPayload: true,
	}
	var err error
	p.readerCut.daemonID, err = upgradeDigest(filepath.Join(previous, "dibd"))
	if err != nil {
		t.Fatal(err)
	}
	p.readerCut.cliID, err = upgradeDigest(filepath.Join(previous, "dibs"))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.captureReaderCut(); err != nil {
		t.Fatal("real retain-payload capture failed:", err)
	}
	cut, err := boardbackup.ReadUpgradeCut(p.readerCut.published)
	if err != nil || !cut.PreviousVerified || cut.Previous != "payload" {
		t.Fatalf("published cut did not retain a verified payload: %+v %v", cut, err)
	}
	for name, want := range map[string]string{"dibd": p.readerCut.daemonID, "dibs": p.readerCut.cliID} {
		got, err := upgradeDigest(filepath.Join(p.readerCut.published, "payload", name))
		if err != nil || got != want {
			t.Fatalf("retained %s is not the verified copy: %s %v", name, got, err)
		}
	}
	if err := upgradeRollbackCmd([]string{"--rollback", "--dry-run"}); err != nil {
		t.Fatal("paired cut cannot enter real rollback preview:", err)
	}
	assertNoPairedCutStages(t, p.readerCut.store)
	p.readerCut.cliID = strings.Repeat("0", 64)
	if err := p.captureReaderCut(); err == nil || !strings.Contains(err.Error(), "changed during the upgrade") {
		t.Fatalf("bad retained digest did not refuse capture: %v", err)
	}
	assertNoPairedCutStages(t, p.readerCut.store)
}

func assertNoPairedCutStages(t *testing.T, store string) {
	t.Helper()
	entries, err := os.ReadDir(store)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "cut-") {
			t.Errorf("private capture staging leaked: %s", entry.Name())
		}
	}
	if len(entries) != 1 {
		t.Fatalf("failed capture published another cut: %d entries", len(entries))
	}
}
