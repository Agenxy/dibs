// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUnitRewritePreflightChecksParentBeforeStoppingAnything(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write a mode-0500 directory; requires an ordinary account")
	}
	dir := t.TempDir()
	unit := filepath.Join(dir, "fixture.plist")
	if err := os.WriteFile(unit, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	f, err := os.OpenFile(unit, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal("setup: existing file must still be writable", err)
	}
	_ = f.Close()
	if probe, err := os.CreateTemp(dir, ".fixture-parent-"); err == nil {
		_ = probe.Close()
		t.Fatal("setup: parent must refuse atomic publication")
	}
	if err := unitIsWritable(unit); err == nil {
		t.Fatal("preflight approved a rewrite whose parent cannot publish it")
	}
}
