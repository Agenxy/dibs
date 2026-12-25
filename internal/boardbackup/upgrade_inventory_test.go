// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
