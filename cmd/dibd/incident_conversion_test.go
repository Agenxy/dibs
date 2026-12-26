// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/hostidentity"
	"github.com/agenxy/dibs/internal/incidentfloor"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/procexec"
)

func TestOfflineIncidentConversionRelocatesAndStartsProtectedTwice(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("protected authority requires private Unix directory enforcement")
	}
	source, sourceHome := privateDaemonFixtureDir(t), privateDaemonFixtureDir(t)
	target, targetHome := privateDaemonFixtureDir(t), privateDaemonFixtureDir(t)
	writeLimitBootLedger(t, source, false)
	bootIncidentMachine(t, sourceHome, source, "conversion-source-fixture", "")
	before := fixtureBoardBytes(t, source)
	raw := runOfflineIncidentFixture(t, sourceHome, "conversion-source-fixture",
		"-dir", source, "-incident-cut")

	line, _, _ := bytes.Cut(raw, []byte{'\n'})
	cut, err := incidentfloor.DecodeCut(line)
	if err != nil {
		t.Fatalf("source command did not output its exact receipt: %v; %s", err, raw)
	}
	if cut.Board != "limit-boot" || cut.Serial < 3 || cut.Snapshot != "none" || cut.Machine == "" {
		t.Fatalf("wrong stopped source: %+v", cut)
	}
	if !maps.Equal(before, fixtureBoardBytes(t, source)) {
		t.Fatal("source inspection changed the stopped directory")
	}
	copyConversionFixture(t, source, target)
	receipt := filepath.Join(t.TempDir(), "source-cut.json")
	if err := os.WriteFile(receipt, line, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", targetHome)
	t.Setenv(machineid.EnvOverride, "incident-daemon-test")
	if err := hostidentity.Bind(cut.Board, "protected-fixture-destination", []string{target}); err != nil {
		t.Fatal(err)
	}

	runOfflineIncidentFixture(t, targetHome, "incident-daemon-test",
		"-dir", target, "-convert-incident-floor", receipt, "-relocate")
	if got := strings.TrimSpace(string(readConversionFixture(t, filepath.Join(target, "machine")))); got != machineid.Fingerprint() {
		t.Fatalf("offline conversion did not finish the placement: %q", got)
	}
	if _, err := os.Stat(filepath.Join(target, relocationPendingFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("offline conversion left a relocation pending: %v", err)
	}
	if got := string(readConversionFixture(t, filepath.Join(target, departedFile))); !strings.Contains(got, cut.Board) {
		t.Fatalf("offline conversion lost the old ledger alias: %q", got)
	}
	for range 2 {
		bootIncidentFixture(t, targetHome, target, "", "-require-incident-floor")
	}
	if !maps.Equal(before, fixtureBoardBytes(t, source)) {
		t.Fatal("destination conversion or start changed the stopped source")
	}
}

// CopyFS uses 0666 permissions for regular files. Preserve the stopped
// profile's actual private modes, as the operator's transfer must do.
func copyConversionFixture(t *testing.T, source, target string) {
	t.Helper()
	if err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == source {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		dest := filepath.Join(target, rel)
		if entry.IsDir() {
			return os.Mkdir(dest, info.Mode().Perm())
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(dest, raw, info.Mode().Perm())
	}); err != nil {
		t.Fatal(err)
	}
}

func readConversionFixture(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func runOfflineIncidentFixture(t *testing.T, home, machine string, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := procexec.Command(ctx, os.Args[0], "-test.run=^TestProtectedStartupUsesDaemonEntryPoint$")
	cmd.Env = append(nativeProbeEnv(home, "", ""), "DIBS_NOTIFY=off", "GORACE=atexit_sleep_ms=0",
		"DIBS_MACHINE_ID="+machine, "DIBS_TEST_INCIDENT_DAEMON=1",
		"DIBS_TEST_INCIDENT_ARGS="+strings.Join(append([]string{"dibd"}, args...), "\n"))
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("offline incident command: %v (%s)", err, raw)
	}
	return raw
}
