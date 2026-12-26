// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/incidentfloor"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
)

func TestCustodyAbandonmentPersistsBeforeHigherReservation(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("offline custody requires private Unix directory enforcement")
	}
	t.Setenv(machineid.EnvOverride, "abandonment-fixture-custodian")
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	status, err := InitIncidentCustodian(dir)
	if err != nil {
		t.Fatal(err)
	}
	machine := strings.Repeat("b", 32)
	digest := strings.Repeat("c", 64)
	archive := incidentfloor.Archive{Digest: digest, Board: "fixture", Serial: 2, Head: digest, At: time.Now().UTC()}
	fence := incidentfloor.FenceAttestation{Mode: "checked", Person: "fixture owner", Reason: "writer and supervisor stopped"}
	issue := CustodyAuthorization{
		Incident: incidentfloor.OrdinaryLoss, Fence: fence, Previous: fence, CredentialReview: "fixture reviewed",
		Request: incidentfloor.RestoreRequest{
			Version: 1, Archive: archive, Image: digest, KeyID: digest, Machine: machine,
			SourceFloor: core.IncidentFloor{Binding: machine}, Host: machine, Installation: machine, Challenge: digest,
			SuccessorSigner: abandonmentFixturePin(t),
		},
	}
	first := seedAbandonmentFixture(t, dir, issue)
	second := issue
	second.Request.Challenge = strings.Repeat("d", 64)
	second.Request.Installation = strings.Repeat("e", 32)
	second.Request.SuccessorSigner = abandonmentFixturePin(t)
	second.AcceptOlder = true
	second.AbandonGeneration = 1
	before, err := loadCustodian(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(before.Seed)
	key := ed25519.NewKeyFromSeed(before.Seed)
	defer clear(key)
	board := before.Boards[archive.Board]
	candidate, reuse, err := board.reserve(second, key)
	if err != nil || reuse {
		t.Fatalf("prepare higher grant: %v", err)
	}
	// Stop the grant transaction at the first durable write. No higher
	// reservation or response has occurred yet.
	var checkpoint string
	if err := persistAbandonment(&before, board, candidate, key, &checkpoint); err != nil {
		t.Fatal(err)
	}
	after, err := loadCustodian(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(after.Seed)
	if err := after.requireCheckpoint(checkpoint); err != nil {
		t.Fatal(err)
	}
	board = after.Boards[archive.Board]
	if len(board.Grants) != 1 || len(board.Abandonments) != 1 ||
		board.Abandonments[0].Verify(first, status.Pin) != nil {
		t.Fatal("first durable write did not preserve only the signed abandonment")
	}
	if _, _, err := board.reserve(issue, key); err == nil || !strings.Contains(err.Error(), "grant was abandoned") {
		t.Fatalf("the abandoned grant could be retried after an interruption: %v", err)
	}
	for _, supplied := range []incidentfloor.FenceAttestation{
		{Mode: "named-attestation", Person: "different operator", Reason: "different reason"},
		{},
	} {
		changed := second
		changed.Previous = supplied
		_, _, err := board.reserve(changed, key)
		if err == nil {
			t.Fatal("interrupted abandonment accepted a different attestation")
		}
		recorded := second.Previous
		for _, want := range []string{
			"--previous-fence " + strconv.Quote(recorded.Mode),
			"--previous-operator " + strconv.Quote(recorded.Person),
			"--previous-reason " + strconv.Quote(recorded.Reason),
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("retry error omits recorded %s: %v", want, err)
			}
		}
	}
	resumed, reuse, err := board.reserve(second, key)
	if err != nil || reuse || resumed.Abandoned == nil || *resumed.Abandoned != *candidate.Abandoned {
		t.Fatalf("higher reservation did not recover against the same signed abandonment: %v", err)
	}
}

func seedAbandonmentFixture(t *testing.T, dir string, issue CustodyAuthorization) incidentfloor.SignedRestore {
	t.Helper()
	var signed incidentfloor.SignedRestore
	_, err := withCustodian(dir, func(state *custodyState) error {
		cut := issue.Request.Archive
		board := &custodyBoard{
			Enrollment: incidentfloor.Enrollment{
				Version: 1, BackupSigner: abandonmentFixturePin(t), BackupHub: issue.Request.Machine,
				Source: incidentfloor.Cut{
					Version: 1, Board: cut.Board, Serial: cut.Serial, Head: cut.Head,
					Snapshot: "none", KeyID: cut.Digest, Machine: issue.Request.Machine,
				},
			},
			Archives: []incidentfloor.Archive{cut},
		}
		key := ed25519.NewKeyFromSeed(state.Seed)
		defer clear(key)
		grant, _, err := board.reserve(issue, key)
		if err != nil {
			return err
		}
		signed, err = incidentfloor.SignRestore(grant, key)
		if err == nil {
			board.Grants = append(board.Grants, grant)
			state.Boards[cut.Board] = board
		}
		return err
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

func abandonmentFixturePin(t *testing.T) string {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clear(private)
	return base64.StdEncoding.EncodeToString(public)
}
