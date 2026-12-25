// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLocalUpgradeInventoryScopesAdmissionWithoutWaivingErrors(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "profile")
	if err := CheckLocalUpgradeInventory(dir); err != nil {
		t.Fatal("absent profile is a first install:", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("check created the missing profile:", err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"host.auth", "joined_board_node_id"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := CheckLocalUpgradeInventory(dir); err != nil {
		t.Fatal("joined profile has no local ledger:", err)
	}
	if err := CheckUpgradeInventory(dir); err == nil {
		t.Fatal("unconditional startup/candidate inventory was waived too")
	}
	if err := os.WriteFile(filepath.Join(dir, ledgerName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := CheckLocalUpgradeInventory(dir)
	for _, name := range []string{"host.auth", "joined_board_node_id"} {
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("local board omitted unknown entry %s: %v", name, err)
		}
	}
	if err := CheckLocalUpgradeInventory(filepath.Join(dir, "host.auth")); err == nil {
		t.Fatal("a non-directory lookup error was mistaken for absent ledger")
	}
}

func TestLocalUpgradeInventoryRefusesUnreadableProfile(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("requires Unix directory access checks without root privileges")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if err := CheckLocalUpgradeInventory(dir); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("unreadable is not absent: %v", err)
	}
}

func TestLocalUpgradeInventoryRefusesNonRegularLedger(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ledgerName), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CheckLocalUpgradeInventory(dir); err == nil || !strings.Contains(err.Error(), ledgerName) {
		t.Fatalf("existing nonregular ledger waived inventory: %v", err)
	}
}

func TestUpgradeInventoryDoesNotInitializeOrFollowUnknownEntries(t *testing.T) {
	dir := t.TempDir()
	if err := CheckUpgradeInventory(dir); err != nil {
		t.Fatal("first install has no existing board:", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatal("inventory initialized an empty directory", err)
	}
	for _, name := range []string{"first.json", "last.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "unknown-link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	err = CheckUpgradeInventory(dir)
	for _, name := range []string{"first.json", "last.json", "unknown-link"} {
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("complete inventory omitted %s: %v", name, err)
		}
	}
	entries, err = os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatal("inventory changed the link target", err)
	}
}
