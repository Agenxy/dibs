// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package localtransport

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrivateDirectoryBoundaryDoesNotWaiveProfileAuthorityChecks(t *testing.T) {
	if !Supported() {
		t.Skip("Unix directory access contract")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "tls-ca.pem")
	if err := os.WriteFile(path, []byte("synthetic authority file"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	if err := CheckDirectoryBoundary(dir); err != nil {
		t.Fatal("directory-only boundary inspected child state", err)
	}
	if err := CheckDir(dir, false); err == nil {
		t.Fatal("profile admission lost authority checks after extracting boundary")
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := CheckDirectoryBoundary(dir); err == nil {
		t.Fatal("directory boundary accepted readable parent")
	}
}
