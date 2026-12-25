// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/boardbackup"
)

func TestOfflineReaderCutDoesNotClaimACopyOfEmptyHistory(t *testing.T) {
	p := &plan{upgradeCheck: &boardbackup.UpgradeCheck{Cut: boardbackup.Manifest{Version: 1}}}
	if !p.planOfflineReaderCut(errors.New("no local daemon")) || p.startupReaderCut {
		t.Fatal("empty history must follow startup's no-copy policy")
	}
}

func TestFenceCutFailureRestartsOnlyThePreviousDaemon(t *testing.T) {
	dir := t.TempDir()
	previous := filepath.Join(dir, "retained")
	var started []string
	p := &plan{
		dir: dir, installed: filepath.Join(dir, "unavailable-candidate"),
		serving: true,
		upgradeCheck: &boardbackup.UpgradeCheck{
			Build: "candidate", Cut: boardbackup.Manifest{Version: 1, Node: "fixture"},
		},
		readerCut: &upgradeFenceCut{previous: previous, version: "previous"},
		stop:      func(string) error { return nil },
		start: func(binary, dir, unit string, was daemonState) error {
			started = append(started, binary)
			return nil
		},
		confirm: func(string) error { return nil },
	}
	err := p.cutover()
	if err == nil || !strings.Contains(err.Error(), "stopped board or candidate") {
		t.Fatalf("upgrade should fail before starting the candidate: %v", err)
	}
	if len(started) != 1 || started[0] != filepath.Join(previous, "dibd") {
		t.Fatalf("started %v, want only the previous checked build", started)
	}
}

func TestUpgradeTransactionKeepsOneInstallerPerUser(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	release, err := lockUpgradeTransaction()
	if err != nil {
		t.Fatal(err)
	}
	if second, err := lockUpgradeTransaction(); err == nil {
		second()
		release()
		t.Fatal("a second upgrade acquired the same install lock")
	}
	release()
	second, err := lockUpgradeTransaction()
	if err != nil {
		t.Fatalf("lock not released after cutover: %v", err)
	}
	second()
}
