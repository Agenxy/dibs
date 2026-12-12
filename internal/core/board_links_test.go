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

func TestBoardLinkAcceptancePreservesAliasAndRemotePin(t *testing.T) {
	s := NewState("enrollment", DefaultLimits())
	link := &BoardLink{
		ID: strings.Repeat("b", 32), Alias: "alpha", Remote: "127.0.0.1:4780", PeerPin: strings.Repeat("3", 64),
	}
	prepare := &Op{Kind: OpLinkPrepare, BoardLink: link}
	enterProject(t, s, prepare)
	if row := s.BoardLinkList(t0)[0]; row["state"] != "pending" || row["remote"] != link.Remote {
		t.Fatalf("the admin inventory lost pending enrollment: %v", row)
	}
	if s.AuthorizeBoardLink(link.ID, link.PeerPin) == nil {
		t.Fatal("pending enrollment gave the peer authority")
	}
	if enterProject(t, s, prepare)["id"] != link.ID {
		t.Fatal("preparation is not repeatable")
	}
	other := *link
	other.ID = strings.Repeat("6", 32)
	charterError(t, s, &Op{Kind: OpLinkPrepare, BoardLink: &other}, "E_LINK_ALIAS")
	other.Alias = "UPPER"
	charterError(t, s, &Op{Kind: OpLinkPrepare, BoardLink: &other}, "E_LINK_ARGUMENT")
	confirm := &Op{Kind: OpLinkConfirm, BoardLink: link}
	enterProject(t, s, confirm)
	if s.AuthorizeBoardLink(link.ID, link.PeerPin) != nil {
		t.Fatal("confirmed enrollment refused its pin")
	}
	if row := s.BoardLinkList(t0)[0]; row["state"] != "active" || row["peer_pin"] != nil {
		t.Fatalf("admin inventory failed to project safe enrollment state: %v", row)
	}
}
