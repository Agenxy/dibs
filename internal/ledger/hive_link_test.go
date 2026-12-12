// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestHiveLinkOfferRevokeAndReceiptReplayWithoutRoster(t *testing.T) {
	led, path := newLedger(t)
	st := core.NewState("test", core.DefaultLimits())
	offer := core.HiveLinkOffer{
		SourceNode: strings.Repeat("a", 64), TargetNode: strings.Repeat("b", 64),
		SourcePin: strings.Repeat("c", 64), TargetPin: strings.Repeat("d", 64),
		Nonce: strings.Repeat("1", 32), ExpiresAt: t0.Add(5 * time.Minute).Unix(),
	}
	evidence := core.HiveLinkEvidence{
		HiveID: strings.Repeat("f", 64), PeerGeneration: 14, PeerSequence: 40, LocalGeneration: 3, LocalSequence: 6,
		ObservedAt: t0, RecordsExpireAt: t0.Add(time.Hour).Unix(),
	}
	admit := func(kind string, link core.BoardLink, now time.Time) {
		t.Helper()
		op := &core.Op{Kind: kind, BoardLink: &link, LinkObserved: now}
		if err := st.Admit(op); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		apply(t, st, led, op, now)
	}
	incoming := core.BoardLink{
		ID: offer.ID(), PeerPin: offer.SourcePin,
		Hive: &core.HiveBoardLink{Offer: offer, Evidence: evidence},
	}
	admit(core.OpHiveLinkOffer, incoming, t0)
	admit(core.OpLinkRevoke, incoming, t0.Add(time.Second))
	if err := st.Admit(&core.Op{
		Kind: core.OpHiveLinkOffer, BoardLink: &incoming, LinkObserved: t0.Add(2 * time.Second),
	}); err == nil {
		t.Fatal("revoked pending generation was readmitted")
	}

	later := t0.Add(5 * time.Minute)
	offer.Nonce, offer.ExpiresAt = strings.Repeat("2", 32), later.Add(time.Minute).Unix()
	evidence.ObservedAt = later
	incoming.ID, incoming.Hive = offer.ID(), &core.HiveBoardLink{Offer: offer, Evidence: evidence}
	admit(core.OpHiveLinkOffer, incoming, later)
	accept := incoming
	accept.Alias, accept.Remote = "alpha", "127.0.0.1:4780"
	accept.Hive = &core.HiveBoardLink{
		Offer: offer, Evidence: evidence, AcceptedBy: core.HiveLinkPolicy, PolicyDigest: strings.Repeat("2", 64),
	}
	admit(core.OpHiveLinkAccept, accept, later)
	ready := st.BoardLinks[incoming.ID]
	if len(st.BoardLinks) != 1 || !ready.Ready || ready.Hive.ReceiptSerial != st.Serial {
		t.Fatalf("wrong accepted or expired state: %+v", st.BoardLinks)
	}
	if err := led.Close(); err != nil {
		t.Fatal(err)
	}
	box, err := LoadOrCreateKey(filepath.Join(filepath.Dir(path), "key"))
	if err != nil {
		t.Fatal(err)
	}
	reader, err := OpenReadOnly(path, "test", box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	replayed := core.NewState("test", core.DefaultLimits())
	if _, err := reader.Replay(replayed); err != nil {
		t.Fatal(err)
	}
	if replayed.Serial != st.Serial || !reflect.DeepEqual(replayed.BoardLinks, st.BoardLinks) {
		t.Fatalf("replay differs: wanted %+v at %d, got %+v at %d", st.BoardLinks, st.Serial, replayed.BoardLinks, replayed.Serial)
	}
}
