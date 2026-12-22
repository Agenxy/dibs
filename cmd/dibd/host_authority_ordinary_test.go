// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/hostidentity"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/supgang"
)

func TestDaemonKeepsLegacySupgangStartupWithoutMachineFingerprint(t *testing.T) {
	t.Setenv("DIBS_HOST_ID", "")
	t.Setenv(machineid.EnvOverride, "")
	t.Cleanup(machineid.SetForTest(""))
	dir := t.TempDir()
	pending, live := strings.Repeat("b", 64), strings.Repeat("c", 64)
	supgang.RememberPendingNodeID(dir, pending)
	localRelocationSupgang(t, live)
	eng := engineNamed(t)
	if settled, _ := identifyHost(eng, dir); !settled || eng.HostID() != live {
		t.Fatalf("daemon without a fingerprint skipped its live identity: settled=%v host=%q", settled, eng.HostID())
	}
	if _, err := os.Stat(filepath.Join(dir, supgang.PendingNodeIDFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy startup did not promote the pending identity: %v", err)
	}
}

func TestDaemonRetainsRememberedHostWhenBindingIsDamaged(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("owner-private host binding is required")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv(hostidentity.HostOverride, "")
	t.Setenv(machineid.EnvOverride, "damaged-binding-fixture")
	dir := t.TempDir()
	eng := engineNamed(t)
	board := eng.NodeID()
	if err := writeLines(filepath.Join(dir, "host_id"), []string{"previous-local-host"}); err != nil {
		t.Fatal(err)
	}
	remembered := strings.Repeat("a", 64)
	supgang.RememberNodeID(dir, remembered)
	if err := hostidentity.Bind(board, remembered, []string{dir}); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(paths.RunRegistryDir(), "machine-authority", "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("expected one machine binding: %v", err)
	}
	if err := os.WriteFile(files[0], []byte("damaged fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	localRelocationSupgang(t, strings.Repeat("b", 64))
	if settled, _ := identifyHost(eng, dir); !settled || eng.HostID() != remembered {
		t.Fatalf("daemon did not retain the remembered Supgang identity: settled=%v host=%q", settled, eng.HostID())
	}
}
