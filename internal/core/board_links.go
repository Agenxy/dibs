// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"encoding/hex"
	"maps"
	"slices"
	"time"
)

// Board-link ledger operation kinds and snapshot requirement.
const (
	OpLinkInvite      = "link_invite"
	OpLinkPrepare     = "link_prepare"
	OpLinkRedeem      = "link_redeem"
	OpLinkConfirm     = "link_confirm"
	OpLinkRevoke      = "link_revoke"
	FeatureBoardLinks = "board-links/v1"
	maxBoardLinks     = 64
)

// BoardLink is a local record of one pairwise trust generation. PeerPin is a
// verifier for a link-only key. InviteVerifier never holds the one-use proof.
type BoardLink struct {
	ID             string         `json:"id"`
	Alias          string         `json:"alias,omitempty"`
	Remote         string         `json:"remote,omitempty"`
	PeerPin        string         `json:"peer_pin,omitempty"`
	InviteVerifier string         `json:"invite_verifier,omitempty"`
	InviteUntil    time.Time      `json:"invite_until,omitzero"`
	Issuer         bool           `json:"issuer,omitempty"`
	Ready          bool           `json:"ready,omitempty"`
	Hive           *HiveBoardLink `json:"hive,omitempty"`
}

// BoardLinkError sends the operator back to the private enrollment surface.
func BoardLinkError() *Error {
	return errf("E_LINK_CREDENTIAL", "check dibs link list on both boards and create a fresh invitation if needed",
		"link generation, invitation or peer key is unknown or no longer authorized")
}

func isLinkHex(v string, size int) bool {
	if len(v) != 2*size {
		return false
	}
	_, err := hex.DecodeString(v)
	return err == nil
}

// ValidBoardLinkAlias checks the operator-assigned local name for a peer.
func ValidBoardLinkAlias(v string) bool {
	if len(v) == 0 || len(v) > 48 || v[0] == '-' || v[len(v)-1] == '-' {
		return false
	}
	for _, r := range v {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

func (s *State) admitBoardLink(op *Op) error {
	switch op.Kind {
	case OpLinkInvite, OpLinkPrepare, OpLinkRedeem, OpLinkConfirm, OpLinkRevoke,
		OpHiveLinkOffer, OpHiveLinkAccept, OpHiveLinkConfirm:
	default:
		return nil
	}
	l := op.BoardLink
	if !validBoardLinkOperation(op) {
		return BoardLinkError()
	}
	old, found := s.BoardLinks[l.ID]
	switch op.Kind {
	case OpHiveLinkOffer, OpHiveLinkAccept, OpHiveLinkConfirm:
		return s.admitHiveLink(op)
	case OpLinkInvite, OpLinkPrepare:
		return s.admitNewBoardLink(op, l, old, found)
	case OpLinkRedeem:
		return admitLinkRedeem(op, old)
	case OpLinkConfirm:
		if found && old.Hive == nil && !old.Issuer && old.PeerPin == l.PeerPin {
			return nil
		}
	case OpLinkRevoke:
		if found && !old.hiveRevoked() {
			return nil
		}
	}
	return BoardLinkError()
}

func validBoardLinkOperation(op *Op) bool {
	return op.BoardLink != nil && isLinkHex(op.BoardLink.ID, 16) && op.Token == "" && op.HostPrincipal == (HostPrincipal{})
}

func admitLinkRedeem(op *Op, old BoardLink) error {
	pin := op.BoardLink.PeerPin
	if old.Hive != nil || !old.Issuer || !op.LinkProofAccepted || !isLinkHex(pin, 32) {
		return BoardLinkError()
	}
	if old.Ready && old.PeerPin == pin || !old.Ready && op.LinkObserved.Before(old.InviteUntil) {
		return nil
	}
	return BoardLinkError()
}

func validLinkProposal(op *Op, l *BoardLink) bool {
	if l.Hive != nil {
		return false
	}
	if op.Kind == OpLinkInvite {
		return l.Issuer && isLinkHex(l.InviteVerifier, 32) && l.PeerPin == "" && op.LinkObserved.Before(l.InviteUntil)
	}
	return !l.Issuer && isLinkHex(l.PeerPin, 32) && l.InviteVerifier == ""
}

func (s *State) admitNewBoardLink(op *Op, l *BoardLink, old BoardLink, found bool) error {
	if !ValidBoardLinkAlias(l.Alias) || l.Remote == "" || len(l.Remote) > 255 || l.Ready {
		return errf("E_LINK_ARGUMENT", "use dibs link create or accept with a lowercase board alias and host:port",
			"invalid link alias or endpoint")
	}
	if !validLinkProposal(op, l) {
		return BoardLinkError()
	}
	if found {
		if op.Kind == OpLinkPrepare && samePreparedLink(old, *l) {
			return nil
		}
		return BoardLinkError()
	}
	if _, exists := s.boardLinkAliasAt(l.Alias, op.LinkObserved); exists {
		return errf("E_LINK_ALIAS", "choose a different alias or revoke the old entry with dibs link revoke",
			"board alias %q is already in use", l.Alias)
	}
	if total, _ := s.boardLinkCount(op.LinkObserved); total >= maxBoardLinks {
		return errf("E_LINK_LIMIT", "list and revoke an unused link before creating another",
			"board link limit reached")
	}
	return nil
}

func samePreparedLink(old, incoming BoardLink) bool {
	return old.Hive == nil && !old.Issuer && old.Alias == incoming.Alias &&
		old.Remote == incoming.Remote && old.PeerPin == incoming.PeerPin
}

func (s *State) applyBoardLink(op *Op, now time.Time) (Result, []Event, error) {
	l := *op.BoardLink
	old, found := s.BoardLinks[l.ID]
	switch op.Kind {
	case OpLinkInvite, OpLinkPrepare:
		if found {
			return old.AdminResult(), nil, nil
		}
		s.pruneHiveLinks(now)
		if s.BoardLinks == nil {
			s.BoardLinks = make(map[string]BoardLink)
		}
	case OpLinkRedeem, OpLinkConfirm:
		if old.Ready {
			return old.AdminResult(), nil, nil
		}
		old.PeerPin, old.Ready = l.PeerPin, true
		l = old
	case OpLinkRevoke:
		s.revokeLinkMail(l.ID, now)
		delete(s.BoardLinks, l.ID)
		s.retainHiveLinkRevocation(old, now)
		l = old
	}
	if op.Kind != OpLinkRevoke {
		s.BoardLinks[l.ID] = l
	}
	events := []Event{{Type: op.Kind, Data: map[string]any{"link_id": l.ID, "alias": l.Alias}}}
	s.finish(&events, now)
	if op.Kind == OpLinkRevoke {
		return Result{"ok": true, "alias": l.Alias, "state": "revoked"}, events, nil
	}
	return l.AdminResult(), events, nil
}

// BoardLinkByAlias resolves a strictly local alias, never a remote agent.
func (s *State) BoardLinkByAlias(alias string) (BoardLink, bool) {
	return s.boardLinkAliasAt(alias, time.Time{})
}

func (s *State) boardLinkAliasAt(alias string, now time.Time) (BoardLink, bool) {
	for _, l := range s.BoardLinks {
		if alias != "" && l.Alias == alias && !l.hiveExpires(now) {
			return l, true
		}
	}
	return BoardLink{}, false
}

// AuthorizeBoardLink fences the connection's proved pin against current state.
func (s *State) AuthorizeBoardLink(id, peerPin string) error {
	l := s.BoardLinks[id]
	if !l.Ready || l.PeerPin != peerPin {
		return BoardLinkError()
	}
	return nil
}

// BoardLinkList reports local configuration and state without verifiers.
func (s *State) BoardLinkList(now time.Time) []Result {
	rows := make([]Result, 0, len(s.BoardLinks))
	for _, id := range slices.Sorted(maps.Keys(s.BoardLinks)) {
		l := s.BoardLinks[id]
		row := l.AdminResult()
		if l.Hive != nil {
			if l.hiveExpires(now) {
				row["state"] = "expired"
			}
		} else if l.Issuer && !l.Ready {
			row["invite_until"] = l.InviteUntil
			if !now.Before(l.InviteUntil) {
				row["state"] = "expired"
			}
		}
		rows = append(rows, row)
	}
	return rows
}

// AdminResult projects the link state for the private admin surface.
func (l BoardLink) AdminResult() Result {
	state := "pending"
	if l.Ready {
		state = "active"
	}
	result := Result{"ok": true, "id": l.ID, "alias": l.Alias, "remote": l.Remote, "state": state}
	if h := l.Hive; h != nil {
		if h.Revoked {
			result["state"] = "revoked"
		}
		direction := "inbound"
		if l.Issuer {
			direction = "outbound"
		}
		result["hive"] = Result{
			"direction":   direction,
			"source_node": h.Offer.SourceNode, "target_node": h.Offer.TargetNode, "expires_at": h.Offer.ExpiresAt,
			"accepted_by": h.AcceptedBy, "policy_digest": h.PolicyDigest, "receipt_serial": h.ReceiptSerial,
		}
	}
	return result
}

// ExportLinkAgent selects an address independently of its directory display.
func (s *State) ExportLinkAgent(id string) bool {
	if !s.Answerable(id) {
		return false
	}
	a := s.Agents[id]
	if a.IsAdmin() {
		return true
	}
	for _, p := range s.Projects {
		if p.manager(a) || p.exports(a) {
			return true
		}
	}
	return false
}
