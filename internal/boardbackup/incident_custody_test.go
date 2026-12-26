// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/incidentfloor"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
)

func TestIncidentCustodyColdTakeoverNeedsCurrentCheckpoint(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("offline custody requires private Unix storage")
	}
	t.Setenv(machineid.EnvOverride, "active-custodian-fixture")
	active, spare := t.TempDir(), t.TempDir()
	for _, dir := range []string{active, spare} {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	first, err := InitIncidentCustodian(active)
	if err != nil {
		t.Fatal(err)
	}
	enrollment := incidentfloor.Enrollment{
		Version: 1, BackupSigner: first.Pin, BackupHub: strings.Repeat("a", 32),
		Source: incidentfloor.Cut{
			Version: 1, Board: "fixture", Snapshot: "none", KeyID: strings.Repeat("b", 64), Machine: strings.Repeat("a", 32),
		},
	}
	if _, _, err := EnrollIncidentBoard(active, enrollment); err != nil {
		t.Fatal(err)
	}
	current, err := IncidentCustodyStatus(active)
	if err != nil {
		t.Fatal(err)
	}
	state, err := os.ReadFile(filepath.Join(active, custodyStateName))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(spare, custodyStateName), state, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(machineid.EnvOverride, "cold-custodian-fixture")
	if _, _, err := EnrollIncidentBoard(spare, enrollment); err == nil || !strings.Contains(err.Error(), "cold copy") {
		t.Fatalf("cold custody copy could issue: %v", err)
	}
	fence := incidentfloor.FenceAttestation{Mode: "checked", Person: "fixture operator", Reason: "former issuer fenced"}
	if _, err := TakeOverIncidentCustody(spare, first.Checkpoint, fence); err == nil {
		t.Fatal("spare accepted a stale checkpoint")
	}
	if status, err := IncidentCustodyStatus(spare); err != nil || status.Active || status.Checkpoint != current.Checkpoint {
		t.Fatalf("stale checkpoint changed the copied custody state: %+v, %v", status, err)
	}
	replacement, err := TakeOverIncidentCustody(spare, current.Checkpoint, fence)
	if err != nil || !replacement.Active || replacement.Pin != current.Pin || replacement.Floors["fixture"] != 0 {
		t.Fatalf("verified takeover lost custody state: %+v, %v", replacement, err)
	}
	signed, _, err := EnrollIncidentBoard(spare, enrollment)
	if err != nil {
		t.Fatal(err)
	}
	if err := signed.Verify(current.Pin); err != nil {
		t.Fatal(err)
	}
}

// Restoring the issuer's old state at the exact same machine and path still
// cannot authorize using the independently retained newer checkpoint.
func TestIncidentCustodySamePathRollbackNeedsCurrentCheckpoint(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("offline custody requires private Unix storage")
	}
	t.Setenv(machineid.EnvOverride, "same-path-custodian")
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	initial, err := InitIncidentCustodian(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, custodyStateName)
	old, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, checkpoint, err := EnrollIncidentBoard(dir, incidentfloor.Enrollment{
		Version: 1, BackupSigner: initial.Pin, BackupHub: strings.Repeat("a", 32),
		Source: incidentfloor.Cut{
			Version: 1, Board: "fixture", Snapshot: "none", KeyID: strings.Repeat("b", 64), Machine: strings.Repeat("a", 32),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, old, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := AuthorizeIncidentRestore(t.Context(), dir, CustodyAuthorization{
		Incident: incidentfloor.OrdinaryLoss, Checkpoint: checkpoint,
	}); err == nil || !strings.Contains(err.Error(), "independently retained current custody checkpoint") {
		t.Fatalf("same-path rollback used a stale custody checkpoint: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(old, after) {
		t.Fatalf("refused issuance changed the restored custody history: %v", err)
	}
}
