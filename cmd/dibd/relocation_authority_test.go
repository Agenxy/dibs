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
	"github.com/agenxy/dibs/internal/supgang"
)

func TestRelocationNeedsAMachineFingerprintBeforeWritingIntent(t *testing.T) {
	t.Setenv(machineid.EnvOverride, "")
	t.Cleanup(machineid.SetForTest(""))
	dir := t.TempDir()
	moved, err := checkRelocation(dir, true, "fixture-board")
	if moved || err == nil || !strings.Contains(err.Error(), machineid.EnvOverride) {
		t.Fatalf("explicit relocation without a machine fingerprint: moved=%t err=%v", moved, err)
	}
	if _, err := os.Stat(filepath.Join(dir, relocationPendingFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("relocation touched its intent without a fingerprint: %v", err)
	}
}

func TestBoundHostSurvivesPendingAndLaterLiveSupgangIdentity(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("owner-private authority is required")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv(machineid.EnvOverride, "fixture-this-machine")
	t.Setenv(hostidentity.HostOverride, "")
	dir := t.TempDir()
	bound, other := strings.Repeat("b", 64), strings.Repeat("c", 64)
	if err := hostidentity.Bind(boardNode, bound, []string{dir}); err != nil {
		t.Fatal(err)
	}
	if err := writeLines(filepath.Join(dir, supgang.PendingNodeIDFile), []string{other}); err != nil {
		t.Fatal(err)
	}
	localRelocationSupgang(t, other)
	eng := engineNamed(t)
	if settled, _ := identifyHost(eng, dir); !settled || eng.HostID() != bound {
		t.Fatalf("a later Supgang identity superseded the binding: %s", eng.HostID())
	}
	if pending := readTrimmed(filepath.Join(dir, supgang.PendingNodeIDFile)); pending != other {
		t.Fatal("bound startup consumed or promoted the pending Supgang identity")
	}
	t.Setenv(hostidentity.HostOverride, "explicit-fixture")
	eng = engineNamed(t)
	if _, _ = identifyHost(eng, dir); eng.HostID() != "explicit-fixture" {
		t.Fatalf("the explicit host override lost precedence: %s", eng.HostID())
	}
}
