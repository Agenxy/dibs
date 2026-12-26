// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func TestCustodyBatchIntakeNamesRejectedArchive(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("offline custody requires private Unix storage")
	}
	t.Setenv(machineid.EnvOverride, "custodian-batch-fixture")
	dir, folder := t.TempDir(), t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := InitIncidentCustodian(dir); err != nil {
		t.Fatal(err)
	}
	pub, current, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, retired, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, checkpoint, err := EnrollIncidentBoard(dir, incidentfloor.Enrollment{
		Version: 1, BackupSigner: base64.StdEncoding.EncodeToString(pub), BackupHub: strings.Repeat("a", 32),
		Source: incidentfloor.Cut{
			Version: 1, Board: "fixture", Snapshot: "none", KeyID: strings.Repeat("b", 64), Machine: strings.Repeat("a", 32),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	writeCustodyIntakeFixture(t, folder, "current.age", current)
	writeCustodyIntakeFixture(t, folder, "retired-signer.age", retired)
	archives, err := ReadCustodyArchiveFolder(folder)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RecordIncidentArchives(dir, archives); err == nil || !strings.Contains(err.Error(), "retired-signer.age") {
		t.Fatalf("failed intake did not identify the archive: %v", err)
	}
	after, err := IncidentCustodyStatus(dir)
	if err != nil || after.Checkpoint != checkpoint {
		t.Fatalf("failed intake committed part of the batch: %v", err)
	}
}

func writeCustodyIntakeFixture(t *testing.T, dir, name string, key ed25519.PrivateKey) {
	t.Helper()
	data := []byte("fixture ciphertext")
	sum := sha256.Sum256(data)
	receipt := Receipt{
		Bytes: int64(len(data)), SHA256: hex.EncodeToString(sum[:]),
		Cut: ReceiptCut{Node: "fixture", Serial: 1, Head: strings.Repeat("c", 64), At: time.Now().UTC()},
	}
	if err := receipt.sign(key); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".receipt.json", raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCustodyFolderIntakeRefusesUnpairedFilesAtAnyDepth(t *testing.T) {
	for _, orphan := range []string{"unpaired.age", "unpaired.age.receipt.json"} {
		t.Run(orphan, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "nested")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, orphan)
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadCustodyArchiveFolder(root); err == nil || !strings.Contains(err.Error(), path) {
				t.Fatalf("orphan was skipped or omitted from the error: %v", err)
			}
		})
	}
}
