// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/incidentfloor"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
)

type protectedArchiveFixture struct {
	cold, archive, identity, custodian string
	receipt, latest                    boardbackup.Receipt
	enrollment                         incidentfloor.SignedEnrollment
	custodyPin                         string
}

const (
	restoreFixtureSource  = "protected-archive-source"
	restoreFixtureTarget  = "protected-archive-replacement"
	restoreFixtureCustody = "protected-archive-custodian"
)

func makeProtectedArchiveFixture(t *testing.T, ctx context.Context) protectedArchiveFixture {
	t.Helper()
	dir, home := privateDaemonFixtureDir(t), privateDaemonFixtureDir(t)
	t.Setenv(machineid.EnvOverride, restoreFixtureSource)
	_, stop, _ := qStartBoardCaptured(t, dir, "HOME="+home, "DIBS_MACHINE_ID="+restoreFixtureSource, "PATH=/usr/bin:/bin")
	stop()
	signer, err := boardbackup.InitSigningKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	raw := runOfflineIncidentFixture(t, home, restoreFixtureSource, "-dir", dir, "-incident-cut")
	line, _, _ := bytes.Cut(raw, []byte{'\n'})
	cut, err := incidentfloor.DecodeCut(line)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(machineid.EnvOverride, restoreFixtureCustody)
	custodian := privateDaemonFixtureDir(t)
	custody, err := boardbackup.InitIncidentCustodian(custodian)
	if err != nil {
		t.Fatal(err)
	}
	enrollment, err := boardbackup.EnrollIncidentBoard(custodian,
		incidentfloor.Enrollment{Version: 1, Source: cut, BackupSigner: signer, BackupHub: cut.Machine})
	if err != nil {
		t.Fatal(err)
	}
	recoveryKeys := filepath.Join(t.TempDir(), "recovery-keys")
	if err := boardbackup.MakeRecoveryKey(recoveryKeys, cut.Machine, strings.Repeat("b", 32), signer); err != nil {
		t.Fatal(err)
	}
	recovery, err := boardbackup.ReadEnrollment(filepath.Join(recoveryKeys, boardbackup.EnrollmentFile))
	if err != nil {
		t.Fatal(err)
	}

	enrollmentFile := writeIncidentArtifact(t, enrollment)
	runOfflineIncidentFixture(t, home, restoreFixtureSource, "-dir", dir, "-enroll-incident-custody",
		enrollmentFile, "-custodian-pin", custody.Pin)
	receiptFile := writeIncidentArtifact(t, cut)
	runOfflineIncidentFixture(t, home, restoreFixtureSource, "-dir", dir, "-convert-incident-floor", receiptFile)

	t.Setenv(machineid.EnvOverride, restoreFixtureSource)
	addr, stop, _ := qStartBoardCaptured(t, dir, "HOME="+home, "DIBS_MACHINE_ID="+restoreFixtureSource,
		"DIBS_Q_PROTECTED=1", "PATH=/usr/bin:/bin")
	client := &http.Client{Transport: localtransport.RoundTripper(dir, localtransport.Local, nil)}
	backupFixtureTool(t, ctx, client, "http://"+addr, "register", map[string]any{
		"name": "ordinary-restore", "nonce": "restore-fixture-mailbox",
	})
	archive := filepath.Join(t.TempDir(), "archive.age")
	receipt, err := boardbackup.Export(ctx, dir, archive, recovery)
	if err != nil {
		t.Fatal(err)
	}
	backupFixtureTool(t, ctx, client, "http://"+addr, "register", map[string]any{
		"name": "newer-backup", "nonce": "fixture-newer-backup-mailbox",
	})
	newerArchive := filepath.Join(t.TempDir(), "newer.age")
	latest, err := boardbackup.Export(ctx, dir, newerArchive, recovery)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	t.Setenv(machineid.EnvOverride, restoreFixtureCustody)
	if err := boardbackup.RecordIncidentArchive(custodian, archive, receipt); err != nil {
		t.Fatal(err)
	}
	if err := boardbackup.RecordIncidentArchive(custodian, newerArchive, latest); err != nil {
		t.Fatal(err)
	}
	identity := filepath.Join(recoveryKeys, boardbackup.RecoveryIdentityFile)
	cold := filepath.Join(privateDaemonFixtureDir(t), "restored")
	if _, err := boardbackup.Restore(ctx, archive, identity, receipt, cold); err != nil {
		t.Fatal(err)
	}
	return protectedArchiveFixture{
		cold: cold, archive: archive, identity: identity,
		custodian: custodian, receipt: receipt, latest: latest, enrollment: enrollment, custodyPin: custody.Pin,
	}
}

func (f protectedArchiveFixture) prepare(t *testing.T, home, final, cold string) incidentfloor.RestoreRequest {
	t.Helper()
	raw := runOfflineIncidentFixture(t, home, restoreFixtureTarget, "-dir", final, "-prepare-incident-restore", cold,
		"-custody-enrollment", writeIncidentArtifact(t, f.enrollment), "-custodian-pin", f.custodyPin)
	line, _, _ := bytes.Cut(raw, []byte{'\n'})
	request, err := incidentfloor.DecodeRestoreRequest(line)
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func (f protectedArchiveFixture) authorize(t *testing.T, ctx context.Context, request incidentfloor.RestoreRequest) incidentfloor.SignedRestore {
	t.Helper()
	t.Setenv(machineid.EnvOverride, restoreFixtureCustody)
	approval := boardbackup.CustodyAuthorization{
		Archive: f.archive, Identity: f.identity, Receipt: f.receipt, Request: request, Incident: incidentfloor.OrdinaryLoss,
		Fence:            incidentfloor.FenceAttestation{Mode: "checked", Person: "fixture operator", Reason: "previous writer exited"},
		Previous:         incidentfloor.FenceAttestation{Mode: "checked", Person: "fixture operator", Reason: "previous destination retired"},
		CredentialReview: "fixture has no enrolled remote credentials",
	}
	if _, err := boardbackup.AuthorizeIncidentRestore(ctx, f.custodian, approval); err == nil ||
		!strings.Contains(err.Error(), "explicitly accept the older cut") {
		t.Fatalf("custodian did not require an explicit older choice: %v", err)
	}
	approval.AcceptOlder = true
	signed, err := boardbackup.AuthorizeIncidentRestore(ctx, f.custodian, approval)
	if err != nil {
		t.Fatal(err)
	}
	if !signed.Grant.AcceptOlder || signed.Grant.Newest != boardbackup.ArchiveIdentity(f.latest) {
		t.Fatal("the signed grant did not preserve the older-cut decision and newest receipt")
	}
	retry, err := boardbackup.AuthorizeIncidentRestore(ctx, f.custodian, approval)
	if err != nil || retry.Digest() != signed.Digest() {
		t.Fatalf("authorization retry reused a generation for a different grant: %v", err)
	}
	return signed
}

func assertIncidentCommandRefused(t *testing.T, home, want string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := offlineIncidentFixtureCommand(ctx, home, restoreFixtureTarget, args...)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), want) {
		t.Fatalf("want refusal %q, got %v\n%s", want, err, out)
	}
}

func TestProtectedRestoreRequiresFreshCustodyGrantAndStarts(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("protected restore requires private Unix authority")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	f := makeProtectedArchiveFixture(t, ctx)
	home := privateDaemonFixtureDir(t)
	first := filepath.Join(privateDaemonFixtureDir(t), "final")
	second := filepath.Join(privateDaemonFixtureDir(t), "other-final")
	fakePub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := writeIncidentArtifact(t, f.enrollment)
	assertIncidentCommandRefused(t, home, "does not match the pinned custodian", "-dir", first,
		"-prepare-incident-restore", f.cold, "-custody-enrollment", cert, "-custodian-pin",
		base64.StdEncoding.EncodeToString(fakePub))
	assertIncidentCommandRefused(t, home, "provide the independently verified Ed25519 public pin", "-dir", first,
		"-prepare-incident-restore", f.cold, "-custody-enrollment", cert, "-custodian-pin", "no-pin")

	request := f.prepare(t, home, first, f.cold)
	signed := authorizeRestoreThroughCLI(t, ctx, f, request)
	file := writeIncidentArtifact(t, signed)
	assertIncidentCommandRefused(t, home, "prepare a fresh private restore challenge", "-dir", second,
		"-restore-incident-floor", file, "-restore-source", f.cold)
	f.prepare(t, home, second, f.cold)
	assertIncidentCommandRefused(t, home, "does not match this installation", "-dir", second,
		"-restore-incident-floor", file, "-restore-source", f.cold)
	if _, err := os.Lstat(second); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wrong recipient acquired a replacement board: %v", err)
	}

	before, err := boardbackup.RestoreImageDigest(f.cold)
	if err != nil {
		t.Fatal(err)
	}
	altered := privateDaemonFixtureDir(t)
	copyConversionFixture(t, f.cold, altered)
	if err := os.WriteFile(filepath.Join(altered, "dibs.toml"), []byte("# changed staged settings\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertIncidentCommandRefused(t, home, "staging image", "-dir", first,
		"-restore-incident-floor", file, "-restore-source", altered)
	if _, err := os.Lstat(first); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wrong archive image created a replacement: %v", err)
	}
	runOfflineIncidentFixture(t, home, restoreFixtureTarget,
		"-dir", first, "-restore-incident-floor", file, "-restore-source", f.cold)
	runOfflineIncidentFixture(t, home, restoreFixtureTarget,
		"-dir", first, "-restore-incident-floor", file, "-restore-source", f.cold)
	bootIncidentMachine(t, home, first, restoreFixtureTarget, "", "-require-incident-floor")
	after, err := boardbackup.RestoreImageDigest(f.cold)
	if err != nil || before != after {
		t.Fatalf("restore changed the retained cold image: %v", err)
	}
}

func authorizeRestoreThroughCLI(
	t *testing.T, ctx context.Context, f protectedArchiveFixture, request incidentfloor.RestoreRequest,
) incidentfloor.SignedRestore {
	t.Helper()
	bin := qBuildCLI(t)
	args := []string{
		"backup", "custody", "authorize", "--dir", f.custodian, "--request", writeIncidentArtifact(t, request),
		"--incident", incidentfloor.OrdinaryLoss, "--archive", f.archive, "--receipt", writeIncidentArtifact(t, f.receipt),
		"--identity", f.identity, "--fence", "checked", "--operator", "fixture operator",
		"--reason", "previous writer exited", "--credential-review", "fixture authority reviewed", "--accept-older-cut",
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = append(nativeProbeEnv(t.TempDir(), "", ""), "DIBS_MACHINE_ID="+restoreFixtureCustody)
	var description bytes.Buffer
	cmd.Stderr = &description
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("offline custodian CLI: %v, %s", err, &description)
	}
	signed, err := incidentfloor.DecodeSignedRestore(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := signed.Verify(f.custodyPin); err != nil {
		t.Fatal(err)
	}
	if !signed.Grant.AcceptOlder || signed.Grant.Newest != boardbackup.ArchiveIdentity(f.latest) ||
		!strings.Contains(description.String(), "Writes after selected serial") {
		t.Fatalf("custodian CLI did not present and record its older backup decision: %s", &description)
	}
	return signed
}

func TestProtectedRestoreSurvivesEachPublicationExit(t *testing.T) {
	if phase := os.Getenv("DIBS_TEST_RESTORE_EXIT"); phase != "" {
		raw, err := os.ReadFile(os.Getenv("DIBS_TEST_RESTORE_GRANT"))
		if err != nil {
			t.Fatal(err)
		}
		signed, err := incidentfloor.DecodeSignedRestore(raw)
		if err != nil {
			t.Fatal(err)
		}
		err = restoreProtectedBoard(os.Getenv("DIBS_TEST_RESTORE_FINAL"), os.Getenv("DIBS_TEST_RESTORE_COLD"),
			signed, func(at string) {
				if at == phase {
					os.Exit(84)
				}
			})
		t.Fatalf("restore did not reach %s: %v", phase, err)
	}
	if !localtransport.Supported() {
		t.Skip("protected restore requires private Unix authority")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	f := makeProtectedArchiveFixture(t, ctx)
	for _, phase := range []string{"reserved", "ledger", "placement", "staged", "published", "ready"} {
		t.Run(phase, func(t *testing.T) {
			home := privateDaemonFixtureDir(t)
			final := filepath.Join(privateDaemonFixtureDir(t), "final")
			request := f.prepare(t, home, final, f.cold)
			signed := f.authorize(t, ctx, request)
			file := writeIncidentArtifact(t, signed)
			restoreFixtureCrash(t, ctx, home, final, f.cold, file, phase)
			if phase != "ready" {
				assertIncompleteRestoreCold(t, home, final)
			}
			runOfflineIncidentFixture(t, home, restoreFixtureTarget,
				"-dir", final, "-restore-incident-floor", file, "-restore-source", f.cold)
			bootIncidentMachine(t, home, final, restoreFixtureTarget, "", "-require-incident-floor")
		})
	}
}

func assertIncompleteRestoreCold(t *testing.T, home, final string) {
	t.Helper()
	parent := filepath.Dir(final)
	before := fixtureBoardBytes(t, parent)
	for _, mode := range [][]string{nil, {"-require-incident-floor"}} {
		bootIncidentMachine(t, home, final, restoreFixtureTarget, "outside incident generation is not committed", mode...)
	}
	if !maps.Equal(before, fixtureBoardBytes(t, parent)) {
		t.Fatal("refused startup changed the pending restore files")
	}
}

func restoreFixtureCrash(t *testing.T, ctx context.Context, home, final, cold, file, phase string) {
	t.Helper()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestProtectedRestoreSurvivesEachPublicationExit$")
	child.Env = append(nativeProbeEnv(home, "", ""), "DIBS_MACHINE_ID="+restoreFixtureTarget,
		"DIBS_TEST_RESTORE_EXIT="+phase, "DIBS_TEST_RESTORE_GRANT="+file,
		"DIBS_TEST_RESTORE_FINAL="+final, "DIBS_TEST_RESTORE_COLD="+cold)
	out, err := child.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 84 {
		t.Fatalf("restore did not crash at %s: %v\n%s", phase, err, out)
	}
}
