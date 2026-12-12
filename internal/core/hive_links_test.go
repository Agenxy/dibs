// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestHiveLinkPendingCapacityAndAcceptanceFreshness(t *testing.T) {
	s := NewState("hive-admission", DefaultLimits())
	op := func(seed int, when time.Time) *Op {
		offer := HiveLinkOffer{
			SourceNode: fmt.Sprintf("%064x", seed), TargetNode: strings.Repeat("a", 64),
			SourcePin: fmt.Sprintf("%064x", seed), TargetPin: strings.Repeat("b", 64),
			Nonce: fmt.Sprintf("%032x", seed), ExpiresAt: when.Add(time.Minute).Unix(),
		}
		return &Op{
			Kind: OpHiveLinkOffer, LinkObserved: when,
			BoardLink: &BoardLink{ID: offer.ID(), PeerPin: offer.SourcePin, Hive: &HiveBoardLink{
				Offer: offer, Evidence: HiveLinkEvidence{
					HiveID: strings.Repeat("f", 64), ObservedAt: when, RecordsExpireAt: when.Add(time.Hour).Unix(),
				},
			}},
		}
	}
	enter := func(proposal *Op) {
		t.Helper()
		if err := s.Admit(proposal); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.Apply(proposal, proposal.LinkObserved); err != nil {
			t.Fatal(err)
		}
	}
	first := op(1, t0)
	enter(first)
	alternate := op(2, t0)
	alternate.BoardLink.Hive.Offer.SourceNode = first.BoardLink.Hive.Offer.SourceNode
	alternate.BoardLink.ID = alternate.BoardLink.Hive.Offer.ID()
	charterError(t, s, alternate, "E_LINK_PENDING")
	for n := 2; n <= maxPendingHiveLinks; n++ {
		enter(op(n, t0))
	}
	charterError(t, s, op(maxPendingHiveLinks+1, t0), "E_LINK_LIMIT")

	link := *first.BoardLink
	hive := *link.Hive
	hive.AcceptedBy = HiveLinkLocalAdmin
	link.Hive, link.Alias, link.Remote = &hive, "alpha", "127.0.0.1:4780"
	stale := &Op{Kind: OpHiveLinkAccept, BoardLink: &link, LinkObserved: t0.Add(hiveLinkProofAge + time.Second)}
	charterError(t, s, stale, "E_LINK_CREDENTIAL")

	enter(op(maxPendingHiveLinks+1, t0.Add(time.Minute)))
	if len(s.BoardLinks) != 1 {
		t.Fatalf("expired offers kept their writer capacity: %d rows", len(s.BoardLinks))
	}
}
