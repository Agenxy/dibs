// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/incidentfloor"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/procexec"
)

func TestProtectedSuccessorAbandonsLostReplacement(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("protected restore requires private Unix authority")
	}
	for _, tc := range []struct {
		name    string
		started bool
	}{
		{"lost-before-publication", false},
		{"lost-after-start-before-enrollment", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exerciseAbandonedReplacement(t, tc.started)
		})
	}
}

func exerciseAbandonedReplacement(t *testing.T, started bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	f := makeProtectedArchiveFixture(t, ctx, false)
	lost := successorTarget{
		dir: filepath.Join(privateDaemonFixtureDir(t), "lost"), home: privateDaemonFixtureDir(t),
		machine: restoreFixtureTarget,
	}
	next := successorTarget{
		dir: filepath.Join(privateDaemonFixtureDir(t), "replacement"), home: privateDaemonFixtureDir(t),
		machine: "protected-archive-recovery-after-loss",
	}
	lostReq := f.prepareSuccessorFixture(t, lost, f.cold, "")
	first := f.authorize(t, ctx, lostReq)
	var staleReady incidentfloor.SignedReady
	if started {
		completeFixtureSuccessor(t, lost, f.cold, first)
		assertSuccessorCustodyHeader(t, lost, "successor-pending")
		staleReady = f.readyReceipt(t, lost.home, lost.dir, lost.machine)
		if err := staleReady.VerifyGrant(first); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(lost.dir, filepath.Join(privateDaemonFixtureDir(t), "offline-fixture")); err != nil {
			t.Fatal(err)
		}
	}
	secondReq := f.prepareSuccessorFixture(t, next, f.cold, "")
	a := successorFixtureApproval(t, f, f, secondReq)
	a.AcceptOlder = true
	a.Previous = incidentfloor.FenceAttestation{
		Mode: "named-attestation", Person: "fixture owner", Reason: "the lost destination is offline and its supervisor is fenced",
	}
	assertAbandonmentInputs(t, ctx, f, a)
	a.AbandonGeneration = 1
	second := authorizeAbandonmentThroughCLI(t, ctx, f, a)
	if second.Grant.Floor.Number != 2 || second.Grant.Abandoned == nil ||
		*second.Grant.Abandoned != incidentfloor.AbandonmentFor(first, a.Previous) {
		t.Fatalf("higher signed grant did not bind the fenced abandoned destination: %+v", second.Grant)
	}
	after := fixtureCustodyStatus(t, f.custodian)
	a.Checkpoint = after.Checkpoint
	retry, cp, err := boardbackup.AuthorizeIncidentRestore(ctx, f.custodian, a)
	if err != nil || retry.Digest() != second.Digest() || cp != after.Checkpoint {
		t.Fatalf("higher grant did not retry exactly: %v", err)
	}
	changed := a
	changed.Previous.Person = "other operator"
	assertGrantRefused(t, ctx, f, changed, "retry the exact abandonment")
	old := successorFixtureApproval(t, f, f, lostReq)
	old.AcceptOlder = true
	assertGrantRefused(t, ctx, f, old, "this restore grant was abandoned")
	if started {
		_, _, err := boardbackup.EnrollIncidentSuccessor(f.custodian, after.Checkpoint, fixtureSuccessorEnrollment(staleReady))
		if err == nil || !strings.Contains(err.Error(), "this generation was abandoned") {
			t.Fatalf("a valid ready receipt from the abandoned board was still enrollable: %v", err)
		}
		assertIntakeCheckpoint(t, f.custodian, after.Checkpoint)
	}
	completeFixtureSuccessor(t, next, f.cold, second)
	f.enrollFixtureSuccessor(t, next.home, next.dir, next.machine)
	assertSuccessorCustodyHeader(t, next, "enrolled")
}

func assertAbandonmentInputs(t *testing.T, ctx context.Context, f protectedArchiveFixture, a boardbackup.CustodyAuthorization) {
	t.Helper()
	assertGrantRefused(t, ctx, f, a, "--abandon-generation 1")
	a.AbandonGeneration = 2
	assertGrantRefused(t, ctx, f, a, "--abandon-generation 1")
	a.AbandonGeneration = 1
	a.AcceptOlder = false
	assertGrantRefused(t, ctx, f, a, "--accept-older-cut")
	a.AcceptOlder = true
	a.Previous.Mode = "unknown"
	assertGrantRefused(t, ctx, f, a, "--previous-fence")
}

func assertGrantRefused(
	t *testing.T, ctx context.Context, f protectedArchiveFixture, a boardbackup.CustodyAuthorization, want string,
) {
	t.Helper()
	if _, _, err := boardbackup.AuthorizeIncidentRestore(ctx, f.custodian, a); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("expected %q from custody: %v", want, err)
	}
	assertIntakeCheckpoint(t, f.custodian, a.Checkpoint)
}

func authorizeAbandonmentThroughCLI(
	t *testing.T, ctx context.Context, f protectedArchiveFixture, a boardbackup.CustodyAuthorization,
) incidentfloor.SignedRestore {
	t.Helper()
	bin := qBuildCLI(t)
	cmd := procexec.Command(ctx, bin, "backup", "custody", "authorize", "--dir", f.custodian,
		"--request", writeIncidentArtifact(t, a.Request), "--incident", incidentfloor.OrdinaryLoss,
		"--checkpoint", a.Checkpoint, "--archive", a.Archive, "--identity", a.Identity,
		"--receipt", writeIncidentArtifact(t, a.Receipt), "--accept-older-cut", "--abandon-generation", "1",
		"--fence", a.Fence.Mode, "--operator", a.Fence.Person, "--reason", a.Fence.Reason,
		"--previous-fence", a.Previous.Mode, "--previous-operator", a.Previous.Person, "--previous-reason", a.Previous.Reason,
		"--credential-review", a.CredentialReview)
	cmd.Env = append(nativeProbeEnv(t.TempDir(), "", ""), "DIBS_MACHINE_ID="+restoreFixtureCustody)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil || !strings.Contains(stderr.String(), "Anything written in that generation is lost") {
		t.Fatalf("offline abandonment command failed or skipped the loss statement: %v, %s", err, &stderr)
	}
	signed, err := incidentfloor.DecodeSignedRestore(raw)
	if err != nil || signed.Verify(f.custodyPin) != nil {
		t.Fatalf("offline abandonment returned an invalid grant: %v", err)
	}
	return signed
}
