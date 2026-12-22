// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package hostidentity

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
)

func TestMachineAuthorityConcurrentBindKeepsOneIdentity(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("owner-private files required")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv(machineid.EnvOverride, "authority-fixture-A")
	const board = "fixture-board"
	errs := make(chan error, 2)
	for _, host := range []string{"first-fixture-host", "second-fixture-host"} {
		go func() { errs <- Bind(board, host, nil) }()
	}
	first, second := <-errs, <-errs
	if (first == nil) == (second == nil) {
		t.Fatalf("want precisely one winner: %v and %v", first, second)
	}
	winning, err := Bound(board)
	if err != nil || (winning != "first-fixture-host" && winning != "second-fixture-host") {
		t.Fatalf("the authority record is not usable: %q %v", winning, err)
	}
	if err := Bind(board, winning, nil); err != nil {
		t.Fatalf("same authority was not idempotent: %v", err)
	}
	_, path, err := authorityPath(board)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("authority file was not published privately")
	}
	t.Setenv(machineid.EnvOverride, "authority-fixture-B")
	if foreign, err := Bound(board); err != nil || foreign != "" {
		t.Fatalf("another machine claimed the saved identity: %q %v", foreign, err)
	}
	_, wrong, err := authorityPath(board)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wrong, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Bound(board); err == nil {
		t.Fatal("a copied record renamed into this machine's slot was trusted")
	}
}

func TestMachineAuthorityCannotBePlacedInsideBoardProfile(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("owner-private files required")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(machineid.EnvOverride, "fixture")
	profile := filepath.Join(home, ".dibs-run")
	if err := os.Mkdir(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Bind("fixture-board", "fixture-host", []string{profile}); err == nil {
		t.Fatal("machine authority would travel with the board folder")
	}
}
