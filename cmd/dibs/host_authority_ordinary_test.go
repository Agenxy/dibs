// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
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

func TestBridgeKeepsLegacyIdentityWithoutMachineFingerprint(t *testing.T) {
	t.Setenv("DIBS_HOST_ID", "")
	t.Setenv(machineid.EnvOverride, "")
	t.Cleanup(machineid.SetForTest(""))
	dir := cliIPCProfile(t)
	const host = "previous-local-host"
	remembered := strings.Repeat("a", 64)
	writeJoinFixture(t, filepath.Join(dir, "node_id"), "fixture-board\n")
	writeJoinFixture(t, filepath.Join(dir, "machine"), "existing-machine-fingerprint\n")
	writeJoinFixture(t, filepath.Join(dir, "host_id"), host+"\n")
	writeJoinFixture(t, filepath.Join(dir, supgang.NodeIDFile), remembered+"\n")
	if got := resolveHostID(dir); got != remembered {
		t.Fatalf("bridge without a fingerprint chose %q, want remembered identity %q", got, remembered)
	}
}

func TestBridgeRetainsRememberedHostWhenBindingIsDamaged(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("owner-private host binding is required")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv(hostidentity.HostOverride, "")
	t.Setenv(machineid.EnvOverride, "damaged-binding-fixture")
	dir := cliIPCProfile(t)
	const board = "fixture-board"
	writeJoinFixture(t, filepath.Join(dir, "node_id"), board+"\n")
	writeJoinFixture(t, filepath.Join(dir, "host_id"), "previous-local-host\n")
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
	if got := resolveHostID(dir); got != remembered {
		t.Fatalf("bridge retained %q, want remembered Supgang identity", got)
	}
	if got := identityOnDisk(dir); got != remembered {
		t.Fatalf("on-disk identity is %q, want remembered Supgang identity", got)
	}
	if got, err := existingLocalHostID(dir, board); err != nil || got != remembered {
		t.Fatalf("binding would retain %q, want remembered Supgang identity: %v", got, err)
	}
}
