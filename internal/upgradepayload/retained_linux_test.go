// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package upgradepayload

import (
	"os"
	"path/filepath"
	"testing"
)

// An install made from the signed Linux archive holds the Mac files beside the
// binaries. Keeping the serving build must work there: it ran ditto and left
// every later upgrade without a previous build.
func TestRetainingAnArchiveInstallNeedsNoMacTools(t *testing.T) {
	source := syntheticPayload(t)
	app := filepath.Join(source, "Dibs.app", "Contents", "MacOS")
	if err := os.MkdirAll(app, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(app, "dibd"), filepath.Join(source, "dibs-presence")} {
		if err := os.WriteFile(path, []byte("a Mac image"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dest := filepath.Join(t.TempDir(), "last-payload")
	if err := Replace(source, dest); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dest)
	if err != nil || len(entries) != 2 || entries[0].Name() != "dibd" || entries[1].Name() != "dibs" {
		t.Fatalf("retained payload = %v %v, want dibd and dibs", entries, err)
	}
}
