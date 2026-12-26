// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/hostidentity"
	"github.com/agenxy/dibs/internal/incidentfloor"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/procexec"
)

type protectedArchiveFixture struct {
	cold, archive, identity, custodian string
	source, sourceHome                 string
	receipt, latest                    boardbackup.Receipt
	enrollment                         incidentfloor.SignedEnrollment
	custodyPin                         string
}

const (
	restoreFixtureSource  = "protected-archive-source"
	restoreFixtureTarget  = "protected-archive-replacement"
	restoreFixtureCustody = "protected-archive-custodian"
)

type archiveFixtureSource struct {
	dir, home string
	cut       incidentfloor.Cut
	fresh     bool
	relocate  bool
}

func makeProtectedArchiveFixture(t *testing.T, ctx context.Context, fresh bool) protectedArchiveFixture {
	t.Helper()
	dir, home := filepath.Join(privateDaemonFixtureDir(t), "source"), privateDaemonFixtureDir(t)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	flag := "-incident-cut"
	if fresh {
		bootIncidentMachine(t, home, dir, restoreFixtureSource, "", "-require-incident-floor")
		flag = "-incident-enrollment-cut"
	} else {
		bootIncidentMachine(t, home, dir, restoreFixtureSource, "")
	}
	source := archiveFixtureSource{
		dir: dir, home: home, cut: archiveFixtureCut(t, home, dir, restoreFixtureSource, flag), fresh: fresh,
	}
	return makeProtectedArchiveFromSource(t, ctx, source)
}

func archiveFixtureCut(t *testing.T, home, dir, machine, flag string) incidentfloor.Cut {
	t.Helper()
	raw := runOfflineIncidentFixture(t, home, machine, "-dir", dir, flag)
	line, _, _ := bytes.Cut(raw, []byte{'\n'})
	cut, err := incidentfloor.DecodeCut(line)
	if err != nil {
		t.Fatal(err)
	}
	return cut
}

func makeProtectedArchiveFromSource(t *testing.T, ctx context.Context, source archiveFixtureSource) protectedArchiveFixture {
	t.Helper()
	dir, home, cut := source.dir, source.home, source.cut
	t.Setenv(machineid.EnvOverride, restoreFixtureSource)
	backupHub := machineid.Fingerprint()
	signer, err := boardbackup.InitSigningKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(machineid.EnvOverride, restoreFixtureCustody)
	custodian := privateDaemonFixtureDir(t)
	custody, err := boardbackup.InitIncidentCustodian(custodian)
	if err != nil {
		t.Fatal(err)
	}
	enrollment, _, err := boardbackup.EnrollIncidentBoard(custodian,
		incidentfloor.Enrollment{Version: 1, Source: cut, BackupSigner: signer, BackupHub: backupHub})
	if err != nil {
		t.Fatal(err)
	}
	recoveryKeys := filepath.Join(t.TempDir(), "recovery-keys")
	if err := boardbackup.MakeRecoveryKey(recoveryKeys, backupHub, strings.Repeat("b", 32), signer); err != nil {
		t.Fatal(err)
	}
	recovery, err := boardbackup.ReadEnrollment(filepath.Join(recoveryKeys, boardbackup.EnrollmentFile))
	if err != nil {
		t.Fatal(err)
	}

	enrollmentFile := writeIncidentArtifact(t, enrollment)
	runOfflineIncidentFixture(t, home, restoreFixtureSource, "-dir", dir, "-enroll-incident-custody",
		enrollmentFile, "-custodian-pin", custody.Pin)
	if !source.fresh {
		receiptFile := writeIncidentArtifact(t, cut)
		args := []string{"-dir", dir, "-convert-incident-floor", receiptFile}
		if source.relocate {
			args = append(args, "-relocate")
		}
		runOfflineIncidentFixture(t, home, restoreFixtureSource, args...)
	}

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
	for i := range 4 {
		backupFixtureTool(t, ctx, client, "http://"+addr, "register", map[string]any{
			"name": fmt.Sprintf("newer-backup-%d", i), "nonce": fmt.Sprintf("fixture-newer-backup-mailbox-%d", i),
		})
	}
	newerFolder := filepath.Join(filepath.Dir(archive), "next-backup")
	if err := os.Mkdir(newerFolder, 0o700); err != nil {
		t.Fatal(err)
	}
	newerArchive := filepath.Join(newerFolder, "newer.age")
	latest, err := boardbackup.Export(ctx, dir, newerArchive, recovery)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	t.Setenv(machineid.EnvOverride, restoreFixtureCustody)
	recordArchiveFixtureFolders(t, ctx, custodian, []boardbackup.CustodyArchive{
		{Path: archive, Receipt: receipt}, {Path: newerArchive, Receipt: latest},
	}, source.fresh)
	identity := filepath.Join(recoveryKeys, boardbackup.RecoveryIdentityFile)
	cold := filepath.Join(privateDaemonFixtureDir(t), "restored")
	if _, err := boardbackup.Restore(ctx, archive, identity, receipt, cold); err != nil {
		t.Fatal(err)
	}
	return protectedArchiveFixture{
		cold: cold, archive: archive, identity: identity, source: dir, sourceHome: home,
		custodian: custodian, receipt: receipt, latest: latest, enrollment: enrollment, custodyPin: custody.Pin,
	}
}

func recordArchiveFixtureFolders(
	t *testing.T, ctx context.Context, custodian string, archives []boardbackup.CustodyArchive, cli bool,
) {
	t.Helper()
	if !cli {
		if _, err := boardbackup.RecordIncidentArchives(custodian, archives); err != nil {
			t.Fatal(err)
		}
		return
	}
	folder := filepath.Dir(archives[0].Path)
	args := []string{"backup", "custody", "intake", "--dir", custodian, "--folder", folder}
	for _, archive := range archives {
		raw, err := json.Marshal(archive.Receipt)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(archive.Path+".receipt.json", raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bin := qBuildCLI(t)
	assertIntakeFixtureRefusals(t, ctx, bin, custodian, folder, args)
	out, err := runCustodyIntakeFixture(t, ctx, bin, args...)
	newest := archives[len(archives)-1]
	summary := fmt.Sprintf("Newest recorded archive in this intake for board %s is generation 0 serial %d at %s from %q.", newest.Receipt.Cut.Node,
		newest.Receipt.Cut.Serial, newest.Receipt.Cut.At.UTC().Format(time.RFC3339Nano), newest.Path)
	if err != nil || !bytes.Contains(out, []byte("Verified receipt signatures and ciphertext for 2 archives")) || !bytes.Contains(out, []byte(summary)) ||
		!bytes.Contains(out, []byte("Custody checkpoint SHA-256")) {
		t.Fatalf("offline folder intake did not report the verified nested archive and checkpoint: %v, %s", err, out)
	}
}

func runCustodyIntakeFixture(t *testing.T, ctx context.Context, bin string, args ...string) ([]byte, error) {
	t.Helper()
	cmd := procexec.Command(ctx, bin, args...)
	cmd.Env = append(nativeProbeEnv(t.TempDir(), "", ""), "DIBS_MACHINE_ID="+restoreFixtureCustody)
	return cmd.CombinedOutput()
}

func assertIntakeFixtureRefusals(t *testing.T, ctx context.Context, bin, custodian, folder string, args []string) {
	t.Helper()
	before, err := boardbackup.IncidentCustodyStatus(custodian)
	if err != nil {
		t.Fatal(err)
	}
	inner := filepath.Join(folder, "extra")
	if err := os.Mkdir(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Run("unreadable-folder", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root can read permission-zero directories")
		}
		if err := os.Chmod(inner, 0); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Chmod(inner, 0o700) }()
		out, err := runCustodyIntakeFixture(t, ctx, bin, args...)
		if err == nil || !bytes.Contains(out, []byte(inner)) {
			t.Fatalf("unreadable subfolder was skipped or omitted from the error: %v, %s", err, out)
		}
		assertIntakeCheckpoint(t, custodian, before.Checkpoint)
	})
	t.Run("symbolic-link", func(t *testing.T) {
		link := filepath.Join(inner, "backup-location")
		if err := os.Symlink(t.TempDir(), link); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Remove(link) }()
		out, err := runCustodyIntakeFixture(t, ctx, bin, args...)
		if err == nil || !bytes.Contains(out, []byte(link)) || !bytes.Contains(out, []byte("symbolic link")) {
			t.Fatalf("symbolic link was skipped or omitted from the error: %v, %s", err, out)
		}
		assertIntakeCheckpoint(t, custodian, before.Checkpoint)
	})
}

func assertIntakeCheckpoint(t *testing.T, custodian, want string) {
	t.Helper()
	after, err := boardbackup.IncidentCustodyStatus(custodian)
	if err != nil || after.Checkpoint != want {
		t.Fatalf("refused intake changed the checkpoint: %v", err)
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
	status, err := boardbackup.IncidentCustodyStatus(f.custodian)
	if err != nil {
		t.Fatal(err)
	}
	approval := boardbackup.CustodyAuthorization{
		Checkpoint: status.Checkpoint,
		Archive:    f.archive, Identity: f.identity, Receipt: f.receipt, Request: request, Incident: incidentfloor.OrdinaryLoss,
		Fence:            incidentfloor.FenceAttestation{Mode: "checked", Person: "fixture operator", Reason: "previous writer exited"},
		Previous:         incidentfloor.FenceAttestation{Mode: "checked", Person: "fixture operator", Reason: "previous destination retired"},
		CredentialReview: "fixture has no enrolled remote credentials",
	}
	if _, _, err := boardbackup.AuthorizeIncidentRestore(ctx, f.custodian, approval); err == nil ||
		!strings.Contains(err.Error(), "--accept-older-cut") {
		t.Fatalf("custodian did not require an explicit older choice: %v", err)
	}
	approval.AcceptOlder = true
	if request.Mode == incidentfloor.SameComputerRebuild {
		approval.Fence = incidentfloor.FenceAttestation{
			Mode: "named-attestation", Person: "fixture owner",
			Reason: "previous service and supervisor stopped and original disk isolated",
		}
		if _, _, err := boardbackup.AuthorizeIncidentRestore(ctx, f.custodian, approval); err == nil ||
			!strings.Contains(err.Error(), "retired installation") {
			t.Fatalf("same-computer grant omitted the retirement attestation: %v", err)
		}
		approval.Retirement = &incidentfloor.Retirement{
			Installation: "fixture original disk", Disposition: "stopped-inaccessible",
		}
	}
	signed, checkpoint, err := boardbackup.AuthorizeIncidentRestore(ctx, f.custodian, approval)
	if err != nil {
		t.Fatal(err)
	}
	if !signed.Grant.AcceptOlder || signed.Grant.Newest != boardbackup.ArchiveIdentity(f.latest) {
		t.Fatal("the signed grant did not preserve the older-cut decision and newest receipt")
	}
	approval.Checkpoint = checkpoint
	retry, _, err := boardbackup.AuthorizeIncidentRestore(ctx, f.custodian, approval)
	if err != nil || retry.Digest() != signed.Digest() {
		t.Fatalf("authorization retry reused a generation for a different grant: %v", err)
	}
	return signed
}

func assertIncidentCommandRefused(t *testing.T, home, want string, args ...string) {
	t.Helper()
	assertIncidentCommandRefusedOn(t, home, restoreFixtureTarget, want, args...)
}

func assertIncidentCommandRefusedOn(t *testing.T, home, machine, want string, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := offlineIncidentFixtureCommand(ctx, home, machine, args...)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), want) {
		t.Fatalf("want refusal %q, got %v\n%s", want, err, out)
	}
	return out
}

func TestProtectedRestoreRequiresFreshCustodyGrantAndStarts(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("protected restore requires private Unix authority")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	f := makeProtectedArchiveFixture(t, ctx, true)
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

	assertIncidentCommandRefusedOn(t, home, restoreFixtureSource, "ordinary replacement requires a different computer",
		"-dir", first, "-prepare-incident-restore", f.cold, "-custody-enrollment", cert, "-custodian-pin", f.custodyPin)
	t.Setenv("HOME", home)
	t.Setenv(machineid.EnvOverride, restoreFixtureTarget)
	const joinedHost = "already-joined-replacement"
	if err := hostidentity.Bind(f.receipt.Cut.Node, joinedHost, []string{f.cold}); err != nil {
		t.Fatal(err)
	}
	request := f.prepare(t, home, first, f.cold)
	if !request.ReuseHost || request.Host != joinedHost {
		t.Fatal("restore did not pin the destination's existing verified binding")
	}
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
	if want := hostidentity.Retained(first); want != joinedHost {
		t.Fatalf("replacement changed the verified host identity: %q", want)
	}
	f.enrollFixtureSuccessor(t, home, first, restoreFixtureTarget)
	assertRestoreBindingConflict(t, ctx, f)
	after, err := boardbackup.RestoreImageDigest(f.cold)
	if err != nil || before != after {
		t.Fatalf("restore changed the retained cold image: %v", err)
	}
}

func TestProtectedRestoreReturnsBoardToFormerWriter(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("protected restore requires private Unix authority")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	const oldHost = "fixture-former-writer"
	const currentHost = "fixture-lost-writer"
	original, originalHome := privateDaemonFixtureDir(t), privateDaemonFixtureDir(t)
	bootIncidentMachine(t, originalHome, original, restoreFixtureTarget, "")
	node := readTrimmed(filepath.Join(original, "node_id"))
	bindRestoreFixtureHost(t, originalHome, original, restoreFixtureTarget, node, oldHost)
	bootIncidentMachine(t, originalHome, original, restoreFixtureTarget, "")
	if got := hostidentity.Retained(original); got != oldHost {
		t.Fatalf("original computer served under %q, want %q", got, oldHost)
	}
	cut := archiveFixtureCut(t, originalHome, original, restoreFixtureTarget, "-incident-cut")
	current, currentHome := privateDaemonFixtureDir(t), privateDaemonFixtureDir(t)
	copyConversionFixture(t, original, current)
	bindRestoreFixtureHost(t, currentHome, current, restoreFixtureSource, node, currentHost)
	f := makeProtectedArchiveFromSource(t, ctx, archiveFixtureSource{
		dir: current, home: currentHome, cut: cut, relocate: true,
	})
	if prior := departedIDs(f.cold); !slices.Contains(prior, oldHost) {
		t.Fatalf("source capture did not preserve the former writer in the departed list: %v", prior)
	}
	target := filepath.Join(privateDaemonFixtureDir(t), "returned")
	request := f.prepare(t, originalHome, target, f.cold)
	if request.Host != oldHost || !request.ReuseHost {
		t.Fatalf("return request did not use the former writer's verified host authority: %q", request.Host)
	}
	grant := f.authorize(t, ctx, request)
	runOfflineIncidentFixture(t, originalHome, restoreFixtureTarget,
		"-dir", target, "-restore-incident-floor", writeIncidentArtifact(t, grant), "-restore-source", f.cold)
	bootIncidentMachine(t, originalHome, target, restoreFixtureTarget, "", "-require-incident-floor")
	if departed := departedIDs(target); slices.Contains(departed, oldHost) || !slices.Contains(departed, currentHost) {
		t.Fatalf("returned board did not release its host and keep the lost host departed: %v", departed)
	}
	if got := hostidentity.Retained(target); got != oldHost {
		t.Fatalf("returned board serves under %q, want original host %q", got, oldHost)
	}
}

func bindRestoreFixtureHost(t *testing.T, home, dir, machine, board, host string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv(machineid.EnvOverride, machine)
	if err := hostidentity.Bind(board, host, []string{dir}); err != nil {
		t.Fatal(err)
	}
}

func assertRestoreBindingConflict(t *testing.T, ctx context.Context, f protectedArchiveFixture) {
	t.Helper()
	home := privateDaemonFixtureDir(t)
	final := filepath.Join(privateDaemonFixtureDir(t), "conflict")
	request := f.prepare(t, home, final, f.cold)
	if request.ReuseHost || request.Host == request.Installation || request.Host == "" {
		t.Fatal("unbound replacement did not request a separate host identity")
	}
	signed := f.authorize(t, ctx, request)
	t.Setenv("HOME", home)
	t.Setenv(machineid.EnvOverride, restoreFixtureTarget)
	if err := hostidentity.Bind(request.Archive.Board, "new-conflicting-binding", []string{f.cold}); err != nil {
		t.Fatal(err)
	}
	before := fixtureBoardBytes(t, home)
	assertIncidentCommandRefused(t, home, "destination host binding changed", "-dir", final,
		"-restore-incident-floor", writeIncidentArtifact(t, signed), "-restore-source", f.cold)
	if !maps.Equal(before, fixtureBoardBytes(t, home)) {
		t.Fatal("conflicting host binding changed the outside restore state")
	}
	if _, err := os.Lstat(final); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("host conflict created a replacement: %v", err)
	}
}

func authorizeRestoreThroughCLI(
	t *testing.T, ctx context.Context, f protectedArchiveFixture, request incidentfloor.RestoreRequest,
) incidentfloor.SignedRestore {
	t.Helper()
	status, err := boardbackup.IncidentCustodyStatus(f.custodian)
	if err != nil {
		t.Fatal(err)
	}
	bin := qBuildCLI(t)
	args := []string{
		"backup", "custody", "authorize", "--dir", f.custodian, "--request", writeIncidentArtifact(t, request),
		"--incident", incidentfloor.OrdinaryLoss, "--checkpoint", status.Checkpoint, "--archive", f.archive, "--receipt", writeIncidentArtifact(t, f.receipt),
		"--identity", f.identity, "--fence", "checked", "--operator", "fixture operator",
		"--reason", "previous writer exited", "--credential-review", "fixture authority reviewed", "--accept-older-cut",
	}
	assertCustodyAuthorizationGuards(t, ctx, f.custodian, bin, status.Checkpoint, args)
	cmd := procexec.Command(ctx, bin, args...)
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
		!strings.Contains(description.String(), "Changes after the selected cut") ||
		!strings.Contains(description.String(), "Custody checkpoint SHA-256") {
		t.Fatalf("custodian CLI did not present and record its older backup decision: %s", &description)
	}
	return signed
}

func assertCustodyAuthorizationGuards(
	t *testing.T, ctx context.Context, custodian, bin, checkpoint string, args []string,
) {
	t.Helper()
	for _, trial := range []struct {
		flag, value, want string
	}{
		{"--checkpoint", strings.Repeat("0", 64), "independently retained current custody checkpoint"},
		{"--reason", strings.Repeat("<", 1024), "signed restore grant exceeds 8 KiB"},
	} {
		rejected := append(append([]string{}, args...), trial.flag, trial.value)
		if trial.flag == "--reason" {
			rejected = append(rejected, "--credential-review", strings.Repeat(">", 1024))
		}
		cmd := procexec.Command(ctx, bin, rejected...)
		cmd.Env = append(nativeProbeEnv(t.TempDir(), "", ""), "DIBS_MACHINE_ID="+restoreFixtureCustody)
		if out, err := cmd.CombinedOutput(); err == nil || !bytes.Contains(out, []byte(trial.want)) {
			t.Fatalf("custody authorization must refuse %s: %v, %s", trial.flag, err, out)
		}
	}
	status, err := boardbackup.IncidentCustodyStatus(custodian)
	if err != nil || status.Checkpoint != checkpoint {
		t.Fatalf("refused grant reserved a generation or altered custody: %v", err)
	}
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
	f := makeProtectedArchiveFixture(t, ctx, false)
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
			if phase == "published" {
				assertIncidentCommandRefused(t, home, "complete the exact signed protected restore",
					"-dir", final, "-incident-successor-ready")
			}
			runOfflineIncidentFixture(t, home, restoreFixtureTarget,
				"-dir", final, "-restore-incident-floor", file, "-restore-source", f.cold)
			f.enrollFixtureSuccessor(t, home, final, restoreFixtureTarget)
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
	child := procexec.Command(ctx, os.Args[0], "-test.run=^TestProtectedRestoreSurvivesEachPublicationExit$")
	child.Env = append(nativeProbeEnv(home, "", ""), "DIBS_MACHINE_ID="+restoreFixtureTarget,
		"DIBS_TEST_RESTORE_EXIT="+phase, "DIBS_TEST_RESTORE_GRANT="+file,
		"DIBS_TEST_RESTORE_FINAL="+final, "DIBS_TEST_RESTORE_COLD="+cold)
	out, err := child.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 84 {
		t.Fatalf("restore did not crash at %s: %v\n%s", phase, err, out)
	}
}
