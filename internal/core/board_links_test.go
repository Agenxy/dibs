// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"strings"
	"testing"
	"time"
)

func TestBoardLinkProofExpiresAndPinsTheFirstPeer(t *testing.T) {
	s := NewState("link-policy", DefaultLimits())
	id := strings.Repeat("a", 32)
	one, two := strings.Repeat("1", 64), strings.Repeat("2", 64)
	invite := &Op{Kind: OpLinkInvite, LinkObserved: t0, BoardLink: &BoardLink{
		ID: id, Alias: "beta", Remote: "127.0.0.1:4780", Issuer: true,
		InviteVerifier: strings.Repeat("3", 64), InviteUntil: t0.Add(time.Minute),
	}}
	enterProject(t, s, invite)
	redeem := &Op{
		Kind: OpLinkRedeem, BoardLink: &BoardLink{ID: id, PeerPin: one},
		LinkObserved: t0, LinkProofAccepted: true,
	}
	withoutProof := *redeem
	withoutProof.LinkProofAccepted = false
	charterError(t, s, &withoutProof, "E_LINK_CREDENTIAL")
	expired := *redeem
	expired.LinkObserved = t0.Add(time.Minute)
	charterError(t, s, &expired, "E_LINK_CREDENTIAL")
	enterProject(t, s, redeem)
	serial := s.Serial
	enterProject(t, s, redeem)
	if s.Serial != serial || s.AuthorizeBoardLink(id, one) != nil {
		t.Fatal("same-identity retry mutated enrollment or lost its authority")
	}
	redeem.BoardLink.PeerPin = two
	charterError(t, s, redeem, "E_LINK_CREDENTIAL")
	revoke := &Op{Kind: OpLinkRevoke, BoardLink: &BoardLink{ID: id}}
	enterProject(t, s, revoke)
	if s.AuthorizeBoardLink(id, one) == nil {
		t.Fatal("revocation left the session pin authorized")
	}
}
