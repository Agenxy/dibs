// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/supgang"
)

func TestHostBindPreservesTheExistingIdentityWithoutSupgang(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("owner-private machine authority is required")
	}
	dir, original := prepareHostAuthorityFixture(t)
	if err := hostCmd([]string{"bind"}); err != nil {
		t.Fatalf("bind the identity already used by this board: %v", err)
	}
	replacement := strings.Repeat("b", 64)
	writeJoinFixture(t, filepath.Join(dir, supgang.NodeIDFile), replacement)
	writeJoinFixture(t, filepath.Join(dir, supgang.PendingNodeIDFile), replacement)
	if got := resolveHostID(dir); got != original {
		t.Fatalf("bound host changed with the data-directory caches: %q", got)
	}
	t.Setenv("DIBS_HOST_ID", "explicit-fixture")
	if got := resolveHostID(dir); got != "explicit-fixture" {
		t.Fatalf("the explicit host override lost precedence: %q", got)
	}
}

func TestHostBindRejectsDisagreeingProfilesAndCopiedMachine(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("owner-private profiles required")
	}
	dir, _ := prepareHostAuthorityFixture(t)
	second := cliIPCProfile(t)
	writeJoinFixture(t, filepath.Join(second, "machine"), machineid.Fingerprint()+"\n")
	writeJoinFixture(t, filepath.Join(second, "node_id"), "fixture-board\n")
	writeJoinFixture(t, filepath.Join(second, supgang.NodeIDFile), strings.Repeat("b", 64)+"\n")
	if err := hostCmd([]string{"bind", "--from", dir, "--from", second}); err == nil ||
		!strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), second) {
		t.Fatalf("conflicting profiles were accepted or not named: %v", err)
	}
	t.Setenv(machineid.EnvOverride, "synthetic-different-computer")
	if err := hostCmd([]string{"bind", "--from", dir}); err == nil {
		t.Fatal("an explicitly selected foreign board supplied its source identity")
	}
	if got := resolveHostID(dir); got != "" {
		t.Fatalf("a bridge stamped an ID from its foreign board copy: %q", got)
	}
}

func TestDoctorSuggestsBindingWithoutBlockingOrdinaryProfiles(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("owner-private authority is required")
	}
	dir, _ := prepareHostAuthorityFixture(t)
	d := &diagnosis{json: true}
	d.checkHostAuthority(dir)
	if d.warns != 1 || d.probs != 0 || !strings.Contains(d.checks[0].Fix, "dibs host bind") {
		t.Fatal("missing local authority did not produce a status-neutral corrective warning")
	}
}

func prepareHostAuthorityFixture(t *testing.T) (string, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	t.Setenv("DIBS_HOST_ID", "")
	t.Setenv(machineid.EnvOverride, "synthetic-origin-computer")
	dir := cliIPCProfile(t)
	t.Setenv("DIBS_DIR", dir)
	const board = "fixture-board"
	existing := strings.Repeat("a", 64)
	writeJoinFixture(t, filepath.Join(dir, "node_id"), board+"\n")
	writeJoinFixture(t, filepath.Join(dir, "machine"), machineid.Fingerprint()+"\n")
	writeJoinFixture(t, filepath.Join(dir, supgang.NodeIDFile), existing+"\n")
	return dir, existing
}
