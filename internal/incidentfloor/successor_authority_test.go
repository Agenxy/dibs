// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package incidentfloor

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/machineid"
)

func TestSuccessorAuthorityStoresMaximalSignedFields(t *testing.T) {
	_, fixtureStore := fixture(t)
	// Exercise the Linux pathname byte ceiling, including characters
	// with the largest JSON escaping overhead. The board need not exist
	// for a prepared request to hold outside authority.
	profile := filepath.Join(filepath.Dir(fixtureStore.profile), strings.Repeat(strings.Repeat("<", 200)+"/", 21))
	profile = profile[:4095]
	store, err := ForProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.initializeStore(); err != nil {
		t.Fatal(err)
	}
	custodyKey, custodyPin := authorityTestSigner(t)
	_, sourcePin := authorityTestSigner(t)
	newKey, newPin := authorityTestSigner(t)
	machine := machineid.Fingerprint()
	maxID := strings.Repeat("<", 256)
	latest := Cut{
		Version: 1, Board: maxID, Serial: math.MaxUint64 - 1, Head: strings.Repeat("a", 64),
		Snapshot: strings.Repeat("b", 64), KeyID: strings.Repeat("c", 64), Machine: machine,
	}
	initial, err := SignEnrollment(Enrollment{Version: 1, Source: latest, BackupSigner: sourcePin, BackupHub: machine}, custodyKey)
	if err != nil {
		t.Fatal(err)
	}
	grant := authorityTestGrant(latest, machine, maxID, newPin)
	signedGrant, err := SignRestore(grant, custodyKey)
	if err != nil {
		t.Fatal(err)
	}
	witness := ReadyReceipt{
		Version: 1, GrantDigest: signedGrant.Digest(), Cut: latest, Floor: grant.Floor,
		Installation: grant.Request.Installation, Host: maxID, Signer: newPin,
	}
	signature, err := signArtifact(readyDomain, witness, newKey)
	if err != nil {
		t.Fatal(err)
	}
	receipt := SignedReady{Receipt: witness, Signature: signature}
	successor, err := SignSuccessor(SuccessorEnrollment{
		Version: 1, Ready: receipt, Operator: strings.Repeat(">", 256), Fingerprint: receipt.Fingerprint(),
		PreviousReady: strings.Repeat("a", 64), PreviousCheckpoint: strings.Repeat("b", 64), AcceptUncertainLineage: true,
	}, custodyKey)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(successor)
	if err != nil || len(raw)+1 > TransferLimit {
		t.Fatalf("maximum signed successor does not fit the transfer file: %d bytes, %v", len(raw), err)
	}
	rec := Record{
		Version: 1, Phase: ready, Profile: store.profile, Machine: machine,
		Board: maxID, Floor: grant.Floor, KeyID: latest.KeyID,
		Custody: &Custodian{Pin: custodyPin, Enrollment: initial},
		Recovery: &Recovery{
			Request: grant.Request, GrantDigest: signedGrant.Digest(),
			OutputDigest: strings.Repeat("d", 64), Successor: &successor,
		},
	}
	if err := store.write(rec, false); err != nil {
		t.Fatalf("fully enrolled authority rejected after signing: %v", err)
	}
	if size := len(readTestFile(t, store.path)); size <= TransferLimit {
		t.Fatalf("fixture did not exercise an authority record larger than the transfer bound: %d", size)
	}
	reopened, err := store.Load()
	if err != nil || reopened.Recovery == nil || reopened.Recovery.Successor == nil ||
		artifactDigest(reopened.Recovery.Successor) != artifactDigest(successor) {
		t.Fatalf("outside authority did not reopen with the exact signed successor: %v", err)
	}
}

func authorityTestSigner(t *testing.T) (ed25519.PrivateKey, string) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key, base64.StdEncoding.EncodeToString(pub)
}

func authorityTestGrant(cut Cut, machine, maxID, signer string) RestoreGrant {
	source := core.IncidentFloor{Number: math.MaxUint64 - 1, Binding: strings.Repeat("e", 32)}
	archive := Archive{
		Generation: source.Number, Digest: strings.Repeat("f", 64), Board: maxID,
		Serial: cut.Serial - 1, Head: cut.Head, At: time.Date(9999, 12, 31, 0, 0, 0, 1, time.UTC),
	}
	return RestoreGrant{
		Version: 1, Incident: OrdinaryLoss, Issued: archive.At, Newest: archive, PriorNumber: source.Number,
		Floor: core.IncidentFloor{Number: math.MaxUint64, Binding: strings.Repeat("b", 32)},
		Request: RestoreRequest{
			Version: 1, Archive: archive, Image: strings.Repeat("1", 64), KeyID: cut.KeyID, SourceFloor: source,
			Mode: SameComputerRebuild, FormerMachine: machine,
			Installation: strings.Repeat("2", 32), Host: maxID, ReuseHost: true, Challenge: strings.Repeat("3", 64),
			Machine: machine, SuccessorSigner: signer,
		},
		Fence:            FenceAttestation{Mode: "named-attestation", Person: "fixture owner", Reason: "source retired"},
		PreviousFence:    &FenceAttestation{Mode: "checked", Person: "fixture owner", Reason: "earlier destination fenced"},
		Retirement:       &Retirement{Installation: "fixture disk", Disposition: "stopped-inaccessible"},
		CredentialReview: "fixture reviewed",
	}
}
