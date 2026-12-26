// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"fmt"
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

func (f protectedArchiveFixture) readyReceipt(t *testing.T, home, dir, machine string) incidentfloor.SignedReady {
	t.Helper()
	raw := runOfflineIncidentFixture(t, home, machine, "-dir", dir, "-incident-successor-ready")
	line, _, _ := bytes.Cut(raw, []byte{'\n'})
	ready, err := incidentfloor.DecodeSignedReady(line)
	if err != nil {
		t.Fatal(err)
	}
	return ready
}

func (f protectedArchiveFixture) enrollFixtureSuccessor(
	t *testing.T, home, dir, machine string,
) incidentfloor.SignedSuccessor {
	t.Helper()
	ready := f.readyReceipt(t, home, dir, machine)
	t.Setenv(machineid.EnvOverride, restoreFixtureCustody)
	status := fixtureCustodyStatus(t, f.custodian)
	certificate, _, err := boardbackup.EnrollIncidentSuccessor(f.custodian, status.Checkpoint, fixtureSuccessorEnrollment(ready))
	if err != nil {
		t.Fatal(err)
	}
	runOfflineIncidentFixture(t, home, machine, "-dir", dir, "-enroll-successor-custody", writeIncidentArtifact(t, certificate))
	return certificate
}

func fixtureSuccessorEnrollment(ready incidentfloor.SignedReady) incidentfloor.SuccessorEnrollment {
	return incidentfloor.SuccessorEnrollment{Version: 1, Ready: ready, Operator: "fixture owner", Fingerprint: ready.Fingerprint()}
}

func fixtureCustodyStatus(t *testing.T, dir string) boardbackup.CustodyStatus {
	t.Helper()
	status, err := boardbackup.IncidentCustodyStatus(dir)
	if err != nil {
		t.Fatal(err)
	}
	return status
}

func TestProtectedSuccessorSignerRestoresTwice(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("protected restore requires private Unix authority")
	}
	for _, rebuild := range []bool{false, true} {
		t.Run(fmt.Sprintf("same-computer=%t", rebuild), func(t *testing.T) {
			exerciseSuccessorRestore(t, rebuild)
		})
	}
}

type successorTarget struct {
	dir, home, machine string
	rebuild            bool
}

func exerciseSuccessorRestore(t *testing.T, rebuild bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	f := makeProtectedArchiveFixture(t, ctx, false)
	first := successorTarget{
		filepath.Join(privateDaemonFixtureDir(t), "final"), privateDaemonFixtureDir(t),
		restoreFixtureTarget, rebuild,
	}
	second := successorTarget{
		filepath.Join(privateDaemonFixtureDir(t), "final"), privateDaemonFixtureDir(t),
		"protected-archive-third-computer", rebuild,
	}
	if rebuild {
		first.home, first.machine = f.sourceHome, restoreFixtureSource
		second.home, second.machine = first.home, first.machine
	}
	original := f.prepareSuccessorFixture(t, first, f.cold, "")
	if retry := f.prepareSuccessorFixture(t, first, f.cold, ""); retry != original {
		t.Fatal("destination preparation retry changed its grant challenge or prospective signer")
	}
	grant := f.authorize(t, ctx, original)
	waiting := f.prepareSuccessorFixture(t, second, f.cold, "")
	initialCheckpoint := fixtureCustodyStatus(t, f.custodian).Checkpoint
	assertMissingSuccessor(t, ctx, f, grant, waiting, initialCheckpoint)
	completeFixtureSuccessor(t, first, f.cold, grant)

	// Check the real serving path before enrollment. Stop it again before
	// taking the receipt, so the observed cut stays fixed until installation.
	assertSuccessorCustodyHeader(t, first, "successor-pending")
	ready := f.readyReceipt(t, first.home, first.dir, first.machine)
	if err := ready.VerifyGrant(grant); err != nil {
		t.Fatal(err)
	}
	certificate := enrollSuccessorThroughCLI(t, ctx, f, first, ready)
	assertSuccessorCustodyHeader(t, first, "enrolled")

	nextArchive := exportSuccessorFixture(t, ctx, first, original.SuccessorSigner)
	if nextArchive.receipt.Cut.Serial >= f.latest.Cut.Serial {
		t.Fatalf("fixture needs a lower serial in the newer generation: %d >= %d", nextArchive.receipt.Cut.Serial, f.latest.Cut.Serial)
	}
	t.Setenv(machineid.EnvOverride, restoreFixtureCustody)
	if _, err := boardbackup.RecordIncidentArchives(f.custodian, []boardbackup.CustodyArchive{
		{Path: nextArchive.archive, Receipt: nextArchive.receipt},
	}); err != nil {
		t.Fatal(err)
	}
	oldLater := waiting
	oldLater.Archive = boardbackup.ArchiveIdentity(f.latest)
	choice, err := boardbackup.PreviewIncidentRestore(f.custodian, oldLater)
	if err != nil || !choice.Older || choice.Newest.Generation != 1 ||
		!strings.Contains(choice.Lineage, "outside the latest authorized restore lineage") {
		t.Fatalf("custodian misidentified newest generation or lineage: %+v, %v", choice, err)
	}

	second.dir = filepath.Join(privateDaemonFixtureDir(t), "second-final")
	request := f.prepareSuccessorFixture(t, second, nextArchive.cold, writeIncidentArtifact(t, certificate))
	if first.machine == second.machine && !request.ReuseHost {
		t.Fatal("second same-computer rebuild lost the established host binding")
	}
	if request.Archive.Generation != 1 || request.SuccessorSigner == original.SuccessorSigner {
		t.Fatal("second destination lost the backup generation or reused a signer")
	}
	approval := successorFixtureApproval(t, f, nextArchive, request)
	verifyReusedSignerRefused(t, ctx, f, approval, original.SuccessorSigner)
	nextGrant, checkpoint, err := boardbackup.AuthorizeIncidentRestore(ctx, f.custodian, approval)
	if err != nil || nextGrant.Grant.Floor.Number != 2 || nextGrant.Grant.AcceptOlder {
		t.Fatalf("newer-generation backup did not reserve the second grant: %v", err)
	}
	if _, _, err := boardbackup.EnrollIncidentSuccessor(f.custodian, checkpoint, fixtureSuccessorEnrollment(ready)); err == nil ||
		!strings.Contains(err.Error(), "latest reserved grant") {
		t.Fatalf("custodian enrolled a superseded grant: %v", err)
	}
	completeFixtureSuccessor(t, second, nextArchive.cold, nextGrant)
	f.enrollFixtureSuccessor(t, second.home, second.dir, second.machine)
	assertSuccessorCustodyHeader(t, second, "enrolled")

	if rebuild {
		testSuccessorArchiveInnerGeneration(t, ctx, f, first, original.SuccessorSigner, request)
	}
}

func (f protectedArchiveFixture) prepareSuccessorFixture(
	t *testing.T, target successorTarget, cold, signerFile string,
) incidentfloor.RestoreRequest {
	t.Helper()
	args := []string{
		"-dir", target.dir, "-prepare-incident-restore", cold,
		"-custody-enrollment", writeIncidentArtifact(t, f.enrollment), "-custodian-pin", f.custodyPin,
	}
	if target.rebuild {
		args = append(args, "-same-computer-rebuild")
	}
	if signerFile != "" {
		args = append(args, "-backup-signer-enrollment", signerFile)
	}
	raw := runOfflineIncidentFixture(t, target.home, target.machine, args...)
	line, _, _ := bytes.Cut(raw, []byte{'\n'})
	request, err := incidentfloor.DecodeRestoreRequest(line)
	if err != nil || request.SuccessorSigner == "" {
		t.Fatalf("prepared request needs a prospective signer: %v", err)
	}
	return request
}

func completeFixtureSuccessor(t *testing.T, target successorTarget, cold string, grant incidentfloor.SignedRestore) {
	t.Helper()
	runOfflineIncidentFixture(t, target.home, target.machine, "-dir", target.dir,
		"-restore-incident-floor", writeIncidentArtifact(t, grant), "-restore-source", cold)
}

func assertMissingSuccessor(
	t *testing.T, ctx context.Context, f protectedArchiveFixture,
	grant incidentfloor.SignedRestore, waiting incidentfloor.RestoreRequest, checkpoint string,
) {
	t.Helper()
	approval := successorFixtureApproval(t, f, f, waiting)
	approval.AcceptOlder = true
	if _, _, err := boardbackup.AuthorizeIncidentRestore(ctx, f.custodian, approval); err == nil ||
		!strings.Contains(err.Error(), "has no enrolled successor signer") {
		t.Fatalf("an unused grant did not prevent the next issuance: %v", err)
	}
	waiting.Archive = boardbackup.ArchiveIdentity(f.latest)
	choice, err := boardbackup.PreviewIncidentRestore(f.custodian, waiting)
	if err != nil || choice.HasLatestBackup || choice.LatestGeneration != 1 || !choice.Older || choice.Selected != choice.Newest {
		t.Fatalf("preview did not distinguish a generation with no backup: %+v, %v", choice, err)
	}
	// An unsigned transfer populated from the grant provides no ready witness.
	r := grant.Grant.Request
	ready := incidentfloor.SignedReady{Receipt: incidentfloor.ReadyReceipt{
		Version: 1, GrantDigest: grant.Digest(), Cut: incidentfloor.Cut{
			Version: 1, Board: r.Archive.Board, Serial: r.Archive.Serial + 1, Head: r.Archive.Head,
			Snapshot: "none", KeyID: r.KeyID, Machine: r.Machine,
		},
		Floor: grant.Grant.Floor, Installation: r.Installation, Host: r.Host, Signer: r.SuccessorSigner,
	}}
	if _, _, err := boardbackup.EnrollIncidentSuccessor(f.custodian, checkpoint, fixtureSuccessorEnrollment(ready)); err == nil ||
		!strings.Contains(err.Error(), "ready receipt signature") {
		t.Fatalf("unused grant with no signed ready receipt was enrolled: %v", err)
	}
	assertIntakeCheckpoint(t, f.custodian, checkpoint)
}

func enrollSuccessorThroughCLI(
	t *testing.T, ctx context.Context, f protectedArchiveFixture, target successorTarget, ready incidentfloor.SignedReady,
) incidentfloor.SignedSuccessor {
	t.Helper()
	status := fixtureCustodyStatus(t, f.custodian)
	enrollment := fixtureSuccessorEnrollment(ready)
	bad := enrollment
	bad.Fingerprint = strings.Repeat("0", 64)
	if _, _, err := boardbackup.EnrollIncidentSuccessor(f.custodian, status.Checkpoint, bad); err == nil ||
		!strings.Contains(err.Error(), "exact ready fingerprint") {
		t.Fatalf("custodian accepted an incorrect compared fingerprint: %v", err)
	}
	assertIntakeCheckpoint(t, f.custodian, status.Checkpoint)
	bin := qBuildCLI(t)
	cmd := exec.CommandContext(ctx, bin, "backup", "custody", "enroll-successor", "--dir", f.custodian,
		"--checkpoint", status.Checkpoint, "--ready", writeIncidentArtifact(t, ready), "--operator", enrollment.Operator,
		"--fingerprint", enrollment.Fingerprint)
	cmd.Env = append(nativeProbeEnv(t.TempDir(), "", ""), "DIBS_MACHINE_ID="+restoreFixtureCustody)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil || !strings.Contains(stderr.String(), "Custody checkpoint SHA-256") {
		t.Fatalf("offline successor enrollment failed: %v, %s", err, &stderr)
	}
	cert, err := incidentfloor.DecodeSignedSuccessor(raw)
	if err != nil || cert.Verify(f.custodyPin) != nil {
		t.Fatalf("offline command returned an invalid successor certificate: %v", err)
	}
	after := fixtureCustodyStatus(t, f.custodian)
	retry, cp, err := boardbackup.EnrollIncidentSuccessor(f.custodian, after.Checkpoint, enrollment)
	if err != nil || cp != after.Checkpoint || !bytes.Equal(retry.Signature, cert.Signature) {
		t.Fatalf("successor enrollment changed on exact retry: %v", err)
	}
	enrollment.Operator = "different operator"
	if _, _, err := boardbackup.EnrollIncidentSuccessor(f.custodian, after.Checkpoint, enrollment); err == nil ||
		!strings.Contains(err.Error(), "already has an enrollment") {
		t.Fatalf("same generation accepted a second enrollment: %v", err)
	}
	assertIntakeCheckpoint(t, f.custodian, after.Checkpoint)
	file := writeIncidentArtifact(t, cert)
	for range 2 {
		runOfflineIncidentFixture(t, target.home, target.machine, "-dir", target.dir, "-enroll-successor-custody", file)
	}
	return cert
}

func assertSuccessorCustodyHeader(t *testing.T, target successorTarget, want string) {
	t.Helper()
	addr, stop, _ := qStartBoardCaptured(t, target.dir, "HOME="+target.home, "DIBS_MACHINE_ID="+target.machine,
		"DIBS_Q_PROTECTED=1", "PATH=/usr/bin:/bin")
	defer stop()
	body := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+addr+"/mcp", body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("X-Dibs-Local", qFixtureSecret)
	client := &http.Client{Transport: localtransport.RoundTripper(target.dir, localtransport.Local, nil), Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if got := resp.Header.Get(incidentfloor.CustodyHeader); got != want {
		t.Fatalf("protected daemon reported custody %q, want %q", got, want)
	}
}

func exportSuccessorFixture(
	t *testing.T, ctx context.Context, target successorTarget, signer string,
) protectedArchiveFixture {
	t.Helper()
	_, stop, _ := qStartBoardCaptured(t, target.dir, "HOME="+target.home, "DIBS_MACHINE_ID="+target.machine,
		"DIBS_Q_PROTECTED=1", "PATH=/usr/bin:/bin")
	defer stop()
	t.Setenv(machineid.EnvOverride, target.machine)
	hub := machineid.Fingerprint()
	t.Setenv(machineid.EnvOverride, restoreFixtureCustody)
	keyDir := filepath.Join(t.TempDir(), "keys")
	if err := boardbackup.MakeRecoveryKey(keyDir, hub, strings.Repeat("b", 32), signer); err != nil {
		t.Fatal(err)
	}
	enrollment, err := boardbackup.ReadEnrollment(filepath.Join(keyDir, boardbackup.EnrollmentFile))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(machineid.EnvOverride, target.machine)
	archive := filepath.Join(t.TempDir(), "successor.age")
	receipt, err := boardbackup.Export(ctx, target.dir, archive, enrollment)
	if err != nil {
		t.Fatal(err)
	}
	identity := filepath.Join(keyDir, boardbackup.RecoveryIdentityFile)
	cold := filepath.Join(privateDaemonFixtureDir(t), "cold")
	if _, err := boardbackup.Restore(ctx, archive, identity, receipt, cold); err != nil {
		t.Fatal(err)
	}
	return protectedArchiveFixture{cold: cold, archive: archive, identity: identity, receipt: receipt}
}

func successorFixtureApproval(
	t *testing.T, f, backup protectedArchiveFixture, req incidentfloor.RestoreRequest,
) boardbackup.CustodyAuthorization {
	t.Helper()
	fence := incidentfloor.FenceAttestation{Mode: "checked", Person: "fixture owner", Reason: "former writer stopped"}
	a := boardbackup.CustodyAuthorization{
		Archive: backup.archive, Identity: backup.identity, Receipt: backup.receipt, Request: req,
		Checkpoint: fixtureCustodyStatus(t, f.custodian).Checkpoint, Incident: incidentfloor.OrdinaryLoss,
		Fence: fence, Previous: fence, CredentialReview: "fixture credentials reviewed",
	}
	if req.Mode == incidentfloor.SameComputerRebuild {
		a.Fence.Mode = "named-attestation"
		a.Retirement = &incidentfloor.Retirement{Installation: "original fixture service", Disposition: "stopped-inaccessible"}
	}
	return a
}

func verifyReusedSignerRefused(
	t *testing.T, ctx context.Context, f protectedArchiveFixture, approval boardbackup.CustodyAuthorization, reused string,
) {
	t.Helper()
	approval.Request.SuccessorSigner = reused
	if _, _, err := boardbackup.AuthorizeIncidentRestore(ctx, f.custodian, approval); err == nil ||
		!strings.Contains(err.Error(), "new generation-specific backup signer") {
		t.Fatalf("custodian accepted a signer already enrolled for this board: %v", err)
	}
	assertIntakeCheckpoint(t, f.custodian, approval.Checkpoint)
}

func testSuccessorArchiveInnerGeneration(
	t *testing.T, ctx context.Context, f protectedArchiveFixture, first successorTarget, signer string,
	other incidentfloor.RestoreRequest,
) {
	t.Helper()
	// This scratch-only negative fixture seals a real generation-zero cut
	// with generation one's signer on the same computer. Intake sees a valid
	// receipt and ciphertext. Custody authorization must open the inner cut.
	seed, err := localtransport.ReadPrivateSingleFile(filepath.Join(first.dir, incidentfloor.BackupSigningKeyFile))
	if err != nil {
		t.Fatal(err)
	}
	defer clear(seed)
	if err := os.WriteFile(filepath.Join(f.source, incidentfloor.BackupSigningKeyFile), seed, 0o600); err != nil {
		t.Fatal(err)
	}
	archive := exportSuccessorFixture(t, ctx, successorTarget{dir: f.source, home: f.sourceHome, machine: first.machine}, signer)
	t.Setenv(machineid.EnvOverride, restoreFixtureCustody)
	if _, err := boardbackup.RecordIncidentArchives(f.custodian, []boardbackup.CustodyArchive{
		{Path: archive.archive, Receipt: archive.receipt},
	}); err != nil {
		t.Fatalf("intake was expected to see only the valid receipt and ciphertext: %v", err)
	}
	other.Archive = boardbackup.ArchiveIdentity(archive.receipt)
	other.Archive.Generation = 1
	other.Image, err = boardbackup.RestoreImageDigest(archive.cold)
	if err != nil {
		t.Fatal(err)
	}
	// Use a fresh proposed signer and challenge to reach the independent
	// image check, without relying on the destination's prepare refusal.
	fresh := f.prepareSuccessorFixture(t, successorTarget{filepath.Join(privateDaemonFixtureDir(t), "fresh"), first.home, first.machine, true}, f.cold, "")
	other.SuccessorSigner, other.Challenge = fresh.SuccessorSigner, fresh.Challenge
	approval := successorFixtureApproval(t, f, archive, other)
	approval.AcceptOlder = true
	if _, _, err := boardbackup.AuthorizeIncidentRestore(ctx, f.custodian, approval); err == nil ||
		!strings.Contains(err.Error(), "selected protected archive and signer generation") {
		t.Fatalf("custodian did not independently reject the mismatched inner floor: %v", err)
	}
	assertIntakeCheckpoint(t, f.custodian, approval.Checkpoint)
}
