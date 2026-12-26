// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/hostidentity"
	"github.com/agenxy/dibs/internal/incidentfloor"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testexec"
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
	t.Run("missing-binding", func(t *testing.T) {
		assertConversionHostHint(t, targetHome, target, receipt)
	})
	t.Setenv("HOME", targetHome)
	t.Setenv(machineid.EnvOverride, "incident-daemon-test")
	if err := hostidentity.Bind(cut.Board, "protected-fixture-destination", []string{target}); err != nil {
		t.Fatal(err)
	}

	enrollFixtureCustody(t, targetHome, target, "incident-daemon-test", cut)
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

func TestIncidentCutAndConversionRequireOriginalSourceMachine(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("protected conversion requires private Unix directory enforcement")
	}
	source, home := privateDaemonFixtureDir(t), privateDaemonFixtureDir(t)
	destinationHome := privateDaemonFixtureDir(t)
	const origin = "conversion-source-machine"
	const other = "conversion-other-machine"
	bootIncidentMachine(t, home, source, origin, "")
	raw := runOfflineIncidentFixture(t, home, origin, "-dir", source, "-incident-cut")
	line, _, _ := bytes.Cut(raw, []byte{'\n'})
	cut, err := incidentfloor.DecodeCut(line)
	if err != nil {
		t.Fatal(err)
	}
	original := fixtureBoardBytes(t, source)
	originalHome := fixtureBoardBytes(t, home)
	assertSourceMachineRefusal(t, destinationHome, other, "different serving computer", "-dir", source, "-incident-cut")
	if !maps.Equal(original, fixtureBoardBytes(t, source)) || !maps.Equal(originalHome, fixtureBoardBytes(t, home)) {
		t.Fatal("refused foreign receipt changed the original board or its authority")
	}
	validReceipt := filepath.Join(t.TempDir(), "valid-source.json")
	if err := os.WriteFile(validReceipt, line, 0o600); err != nil {
		t.Fatal(err)
	}
	cut.Machine = ""
	receipt := filepath.Join(t.TempDir(), "empty-source.json")
	empty, err := json.Marshal(cut)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(receipt, empty, 0o600); err != nil {
		t.Fatal(err)
	}
	assertSourceMachineRefusal(t, home, origin, "missing or invalid source_machine",
		"-dir", source, "-convert-incident-floor", receipt)
	if !maps.Equal(original, fixtureBoardBytes(t, source)) || !maps.Equal(originalHome, fixtureBoardBytes(t, home)) {
		t.Fatal("refused empty receipt changed the board or its authority")
	}

	copyDir := privateDaemonFixtureDir(t)
	copyConversionFixture(t, source, copyDir)
	foreign, noAuthority := fixtureBoardBytes(t, copyDir), fixtureBoardBytes(t, destinationHome)
	assertOfflineConversionRefusal(t, destinationHome, other, []string{"copied board requires verified offline relocation"},
		"-dir", copyDir, "-convert-incident-floor", validReceipt)
	if !maps.Equal(foreign, fixtureBoardBytes(t, copyDir)) || !maps.Equal(noAuthority, fixtureBoardBytes(t, destinationHome)) {
		t.Fatal("refused offline relocation changed the copy or its outside authority")
	}
	if err := os.Remove(filepath.Join(copyDir, machineFile)); err != nil {
		t.Fatal(err)
	}
	cold := fixtureBoardBytes(t, copyDir)
	assertSourceMachineRefusal(t, destinationHome, other, "missing or invalid source_machine",
		"-dir", copyDir, "-incident-cut")
	assertSourceMachineRefusal(t, destinationHome, other, "missing or invalid source_machine",
		"-dir", copyDir, "-convert-incident-floor", receipt)
	assertOfflineConversionRefusal(t, destinationHome, other, []string{"does not match the independently recorded"},
		"-dir", copyDir, "-convert-incident-floor", validReceipt)
	if !maps.Equal(cold, fixtureBoardBytes(t, copyDir)) || !maps.Equal(noAuthority, fixtureBoardBytes(t, destinationHome)) {
		t.Fatal("refused conversion changed the unplaced copy or its outside authority")
	}
}

func assertSourceMachineRefusal(t *testing.T, home, machine, want string, args ...string) {
	t.Helper()
	assertOfflineConversionRefusal(t, home, machine, []string{want, "on the original computer", "never do this on the copy"}, args...)
}

func assertOfflineConversionRefusal(t *testing.T, home, machine string, want []string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := offlineIncidentFixtureCommand(ctx, home, machine, args...)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("command unexpectedly succeeded: %s", out)
	}
	for _, fragment := range want {
		if !bytes.Contains(out, []byte(fragment)) {
			t.Fatalf("want actionable refusal %q, got %v\n%s", fragment, err, out)
		}
	}
}

func assertConversionHostHint(t *testing.T, home, dir, receipt string) {
	t.Helper()
	bin := t.TempDir()
	helper := filepath.Join(bin, "supgang")
	if err := os.WriteFile(helper, testexec.NativeFixtureImage(t), 0o700); err != nil {
		t.Fatal(err)
	}
	prepare := exec.Command(helper, "--dibs-test-prepare")
	prepare.Env = nativeProbeEnv(home, "", "")
	testexec.PrepareExecutable(t, prepare)
	t.Setenv("PATH", bin)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := offlineIncidentFixtureCommand(ctx, home, "incident-daemon-test",
		"-dir", dir, "-convert-incident-floor", receipt, "-relocate")
	host := strings.Repeat("d", 64)
	cmd.Env = append(cmd.Env, `DIBS_TEST_RELOCATION_SUPGANG_RESPONSE={"schema":"supgang.status/v4","status":"ok",`+
		`"node_id":"`+host+`","service":"stopped"}`)
	before := fixtureBoardBytes(t, dir)
	out, err := cmd.CombinedOutput()
	if err == nil || !bytes.Contains(out, []byte("dibs host bind --from <enrolled-destination-profile>")) ||
		!bytes.Contains(out, []byte("dibs host bind --new-board <verified-stopped-copy>")) {
		t.Fatalf("conversion did not name the binding commands with Supgang stopped: %v, %s", err, out)
	}
	if !maps.Equal(before, fixtureBoardBytes(t, dir)) {
		t.Fatal("refused conversion changed the cold board")
	}
}

func TestOfflineIncidentConversionRollbackRequiresDifferentPath(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("protected authority requires private Unix directory enforcement")
	}
	const machine = "incident-daemon-test"
	home, dir := privateDaemonFixtureDir(t), privateDaemonFixtureDir(t)
	retained, rollback := privateDaemonFixtureDir(t), privateDaemonFixtureDir(t)
	writeLimitBootLedger(t, dir, false)
	bootIncidentFixture(t, home, dir, "")
	copyConversionFixture(t, dir, retained)
	before := fixtureBoardBytes(t, retained)
	receipt := filepath.Join(t.TempDir(), "source-cut.json")
	raw := runOfflineIncidentFixture(t, home, machine, "-dir", dir, "-incident-cut")
	line, _, _ := bytes.Cut(raw, []byte{'\n'})
	if err := os.WriteFile(receipt, line, 0o600); err != nil {
		t.Fatal(err)
	}
	cut, err := incidentfloor.DecodeCut(line)
	if err != nil {
		t.Fatal(err)
	}
	enrollFixtureCustody(t, home, dir, machine, cut)
	runOfflineIncidentFixture(t, home, machine, "-dir", dir, "-convert-incident-floor", receipt)
	bootIncidentFixture(t, home, dir, "", "-require-incident-floor")

	// Fence the converted writer before trying either rollback path.
	keptConverted := filepath.Join(privateDaemonFixtureDir(t), "converted")
	if err := os.Rename(dir, keptConverted); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	copyConversionFixture(t, retained, dir)
	bootIncidentFixture(t, home, dir, "this profile requires -require-incident-floor")
	copyConversionFixture(t, retained, rollback)
	bootIncidentFixture(t, home, rollback, "")
	if !maps.Equal(before, fixtureBoardBytes(t, retained)) {
		t.Fatal("rollback changed the retained stopped source")
	}
}

func enrollFixtureCustody(t *testing.T, home, dir, machine string, cut incidentfloor.Cut) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pin := base64.StdEncoding.EncodeToString(pub)
	t.Setenv(machineid.EnvOverride, machine)
	cert, err := incidentfloor.SignEnrollment(incidentfloor.Enrollment{
		Version: 1, Source: cut, BackupSigner: pin, BackupHub: machineid.Fingerprint(),
	}, key)
	if err != nil {
		t.Fatal(err)
	}
	path := writeIncidentArtifact(t, cert)
	runOfflineIncidentFixture(t, home, machine, "-dir", dir, "-enroll-incident-custody", path, "-custodian-pin", pin)
}

func writeIncidentArtifact(t *testing.T, artifact any) string {
	t.Helper()
	raw, err := json.Marshal(artifact)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "artifact.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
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
	cmd := offlineIncidentFixtureCommand(ctx, home, machine, args...)
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("offline incident command: %v (%s)", err, raw)
	}
	return raw
}

func offlineIncidentFixtureCommand(ctx context.Context, home, machine string, args ...string) *exec.Cmd {
	cmd := procexec.Command(ctx, os.Args[0], "-test.run=^TestProtectedStartupUsesDaemonEntryPoint$")
	cmd.Env = append(nativeProbeEnv(home, "", ""), "DIBS_NOTIFY=off", "GORACE=atexit_sleep_ms=0",
		"DIBS_MACHINE_ID="+machine, "DIBS_TEST_INCIDENT_DAEMON=1",
		"DIBS_TEST_INCIDENT_ARGS="+strings.Join(append([]string{"dibd"}, args...), "\n"))
	return cmd
}
