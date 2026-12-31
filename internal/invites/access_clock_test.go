// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package invites

import (
	"testing"
	"time"
)

func TestPersistedInvitationRequiresAProvenRemainingLifetime(t *testing.T) {
	started := time.Date(2026, 12, 30, 18, 50, 42, 0, time.UTC)
	s := Store{Dir: t.TempDir()}
	token, err := s.Mint("scratch-guest", time.Minute, started)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := s.Authenticate(token, started)
	if err != nil {
		t.Fatal(err)
	}
	s.Clock = func() (time.Time, bool) { return time.Time{}, false }
	if _, err := s.Authenticate(token, started); err == nil {
		t.Fatal("fresh unsynchronized process accepted the persisted invite")
	}
	if err := s.CheckGeneration(entry, started); err == nil {
		t.Fatal("an old transfer generation retained access without time evidence")
	}
	if _, err := s.Mint("new-guest", time.Minute, started); err == nil {
		t.Fatal("issued a timed credential without time evidence")
	}
	s.Clock = func() (time.Time, bool) { return started.Add(59 * time.Second), true }
	if _, err := s.Authenticate(token, started.Add(42*time.Minute)); err != nil {
		t.Fatal("raw forward wall step expired a still-live invite:", err)
	}
	s.Clock = func() (time.Time, bool) { return started.Add(time.Minute), true }
	if _, err := s.Authenticate(token, started.Add(-42*time.Minute)); err == nil {
		t.Fatal("raw backward wall step extended an expired invite")
	}
	if err := s.Bind(entry, "scratch-guest"); err == nil {
		t.Fatal("an expired invite was bound")
	}
}

func TestUnsyncedInviteExpiresWithItsIssuingProcess(t *testing.T) {
	raw := time.Date(2038, 12, 30, 18, 50, 42, 0, time.UTC)
	now := time.Date(2026, 12, 30, 18, 50, 42, 0, time.UTC)
	trusted := false
	s := Store{Dir: t.TempDir(), Clock: func() (time.Time, bool) { return now, trusted }}
	issuer := Issuance{By: "issuer", Created: 5, MaxLive: 1}
	old, err := s.MintIssued("process-guest", time.Minute, raw, issuer)
	if err != nil {
		t.Fatalf("same-process invite did not mint before sync: %v", err)
	}
	entry, err := s.Authenticate(old, raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.MintIssued("second-guest", time.Minute, raw, issuer); err == nil {
		t.Fatal("unconfirmed UTC bypassed the issuer's live cap")
	}
	restart := Store{Dir: s.Dir, Clock: func() (time.Time, bool) { return now, true }}
	if _, err := restart.Authenticate(old, now); err == nil {
		t.Fatal("restart accepted an invite whose UTC expiry was never known")
	}
	trusted = true
	if err := s.CheckGeneration(entry, now); err != nil {
		t.Fatalf("the issuing process lost the unelapsed lease on synchronization: %v", err)
	}
	if err := s.Revoke("process-guest"); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckGeneration(entry, now); err == nil {
		t.Fatal("an in-flight generation survived revocation")
	}
}
