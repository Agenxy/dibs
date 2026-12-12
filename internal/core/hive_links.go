// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

// Hive link operations, snapshot feature and acceptance rules.
const (
	OpHiveLinkOffer     = "hive_link_offer"
	OpHiveLinkAccept    = "hive_link_accept"
	OpHiveLinkConfirm   = "hive_link_confirm"
	FeatureHiveLinks    = "hive-links/v1"
	HiveLinkOfferLife   = 15 * time.Minute
	hiveLinkProofAge    = 30 * time.Second
	maxPendingHiveLinks = 16
	HiveLinkLocalAdmin  = "local-board-admin"
	HiveLinkPolicy      = "hive-policy"
)

// HiveLinkOffer binds a proposal to both devices, pins and its one expiry.
// The random nonce makes generations unique even when the same boards retry
// after revoking or expiring an earlier proposal.
type HiveLinkOffer struct {
	SourceNode string `json:"source_node"`
	TargetNode string `json:"target_node"`
	SourcePin  string `json:"source_pin"`
	TargetPin  string `json:"target_pin"`
	Nonce      string `json:"nonce"`
	ExpiresAt  int64  `json:"expires_at"`
}

// ID is stable across transports, request retries and ledger replay.
func (o HiveLinkOffer) ID() string {
	wire := strings.Join([]string{
		"dibs-hive-link-v1", o.SourceNode, o.TargetNode, o.SourcePin, o.TargetPin, o.Nonce,
		strconv.FormatInt(o.ExpiresAt, 10),
	}, "\x00")
	sum := sha256.Sum256([]byte(wire))
	return hex.EncodeToString(sum[:16])
}

// Valid checks wire shape. The writer separately checks its recorded clock.
func (o HiveLinkOffer) Valid() bool {
	return o.SourceNode != o.TargetNode && o.SourcePin != o.TargetPin &&
		ValidHiveIdentity(o.SourceNode) && ValidHiveIdentity(o.TargetNode) &&
		lowerLinkHex(o.SourcePin, 32) && lowerLinkHex(o.TargetPin, 32) &&
		lowerLinkHex(o.Nonce, 16) && o.ExpiresAt > 0
}

// ValidHiveIdentity checks a full Supgang node or hive identifier.
func ValidHiveIdentity(value string) bool { return lowerLinkHex(value, 32) }

func lowerLinkHex(value string, size int) bool {
	return value == strings.ToLower(value) && isLinkHex(value, size)
}

// HiveLinkEvidence is the freshly checked local view of two signed adverts.
// Its collection performs I/O outside the writer. The writer checks the
// recorded observation and expiry before admitting a transition.
type HiveLinkEvidence struct {
	HiveID          string    `json:"hive_id"`
	LocalGeneration uint64    `json:"local_generation"`
	LocalSequence   uint64    `json:"local_sequence"`
	PeerGeneration  uint64    `json:"peer_generation"`
	PeerSequence    uint64    `json:"peer_sequence"`
	ObservedAt      time.Time `json:"observed_at"`
	RecordsExpireAt int64     `json:"records_expire_at"`
}

// HiveBoardLink holds receiver consent and the durable receipt alongside the
// common link key. The receipt serial was assigned by the receiving board.
type HiveBoardLink struct {
	Offer         HiveLinkOffer    `json:"offer"`
	Evidence      HiveLinkEvidence `json:"evidence"`
	AcceptedBy    string           `json:"accepted_by,omitempty"`
	PolicyDigest  string           `json:"policy_digest,omitempty"`
	ReceiptSerial uint64           `json:"receipt_serial,omitempty"`
	Revoked       bool             `json:"revoked,omitempty"`
}

func (h HiveBoardLink) fresh(now time.Time) bool {
	return ValidHiveIdentity(h.Evidence.HiveID) && !h.Evidence.ObservedAt.IsZero() &&
		!now.Before(h.Evidence.ObservedAt) && now.Sub(h.Evidence.ObservedAt) <= hiveLinkProofAge &&
		now.Unix() < h.Evidence.RecordsExpireAt
}

func (l BoardLink) hiveExpires(now time.Time) bool {
	if l.Hive == nil || l.Ready {
		return false
	}
	expiry := time.Unix(l.Hive.Offer.ExpiresAt, 0)
	// Preserve time to recover a lost acceptance receipt on the sending side.
	if l.Issuer && !l.Hive.Revoked {
		expiry = expiry.Add(HiveLinkOfferLife)
	}
	return !now.Before(expiry)
}

func (l BoardLink) hiveRevoked() bool { return l.Hive != nil && l.Hive.Revoked }

func (l BoardLink) hivePeerNode() string {
	if l.Issuer {
		return l.Hive.Offer.TargetNode
	}
	return l.Hive.Offer.SourceNode
}

func (s *State) pruneHiveLinks(now time.Time) {
	for id, link := range s.BoardLinks {
		if link.hiveExpires(now) {
			delete(s.BoardLinks, id)
		}
	}
}

func (s *State) boardLinkCount(now time.Time) (total, hivePending int) {
	for _, link := range s.BoardLinks {
		if !link.hiveExpires(now) {
			total++
			if link.Hive != nil && !link.Ready {
				hivePending++
			}
		}
	}
	return total, hivePending
}

func (s *State) admitHiveLink(op *Op) error {
	link := op.BoardLink
	if !link.validHiveInput() {
		return BoardLinkError()
	}
	old, exists := s.BoardLinks[link.ID]
	if exists && !old.sameHiveOffer(*link) {
		return BoardLinkError()
	}
	switch op.Kind {
	case OpHiveLinkOffer:
		return s.admitHiveOffer(op, old, exists)
	case OpHiveLinkAccept:
		return s.admitHiveAccept(op, old)
	case OpHiveLinkConfirm:
		if exists && old.Issuer && !old.hiveExpires(op.LinkObserved) && link.Hive.ReceiptSerial != 0 &&
			(!old.Ready || link.Hive.ReceiptSerial == old.Hive.ReceiptSerial) {
			return nil
		}
	}
	return BoardLinkError()
}

func (l BoardLink) validHiveInput() bool {
	return l.Hive != nil && l.Hive.Offer.Valid() && l.ID == l.Hive.Offer.ID() &&
		!l.Hive.Revoked && !l.Ready && l.InviteVerifier == ""
}

func (l BoardLink) sameHiveOffer(incoming BoardLink) bool {
	return l.Hive != nil && !l.Hive.Revoked && l.Hive.Offer == incoming.Hive.Offer &&
		l.Issuer == incoming.Issuer && l.PeerPin == incoming.PeerPin
}

func (s *State) admitHiveOffer(op *Op, old BoardLink, exists bool) error {
	link, now := *op.BoardLink, op.LinkObserved
	offer := link.Hive.Offer
	if !link.Hive.validOfferAt(now) {
		return BoardLinkError()
	}
	if link.Issuer {
		if link.PeerPin != offer.TargetPin || !ValidBoardLinkAlias(link.Alias) || !linkRouteShape(link.Remote) {
			return BoardLinkError()
		}
	} else if link.PeerPin != offer.SourcePin || link.Alias != "" || link.Remote != "" {
		return BoardLinkError()
	}
	if exists {
		if old.Issuer && (link.Alias != old.Alias || link.Remote != old.Remote) {
			return BoardLinkError()
		}
		return nil
	}
	return s.admitNewHiveOffer(link, now)
}

func (h HiveBoardLink) validOfferAt(now time.Time) bool {
	expiry := time.Unix(h.Offer.ExpiresAt, 0)
	return now.Before(expiry) && !expiry.After(now.Add(HiveLinkOfferLife)) && h.fresh(now) &&
		h.ReceiptSerial == 0 && h.AcceptedBy == "" && h.PolicyDigest == ""
}

func (s *State) admitNewHiveOffer(link BoardLink, now time.Time) error {
	total, pending := s.boardLinkCount(now)
	if total >= maxBoardLinks || pending >= maxPendingHiveLinks {
		return errf("E_LINK_LIMIT", "use dibs link list and revoke an unused link, or let expired proposals clear",
			"board link or pending hive proposal limit reached")
	}
	if link.Issuer {
		if _, used := s.boardLinkAliasAt(link.Alias, now); used {
			return hiveLinkAliasError(link.Alias)
		}
	}
	for _, candidate := range s.BoardLinks {
		if candidate.Hive != nil && !candidate.Ready && !candidate.Hive.Revoked &&
			!candidate.hiveExpires(now) && candidate.hivePeerNode() == link.hivePeerNode() {
			return errf("E_LINK_PENDING", "use dibs link list to continue or revoke the existing proposal",
				"this peer already has a pending hive link")
		}
	}
	return nil
}

func (s *State) admitHiveAccept(op *Op, old BoardLink) error {
	link := *op.BoardLink
	hive := link.Hive
	if old.Hive == nil || old.Issuer || !ValidBoardLinkAlias(link.Alias) || !linkRouteShape(link.Remote) ||
		hive.ReceiptSerial != 0 || hive.Evidence.HiveID != old.Hive.Evidence.HiveID {
		return BoardLinkError()
	}
	if !hive.validAcceptance() {
		return BoardLinkError()
	}
	if old.Ready {
		if old.Alias == link.Alias && old.Remote == link.Remote {
			return nil
		}
		return BoardLinkError()
	}
	if !hive.fresh(op.LinkObserved) || old.hiveExpires(op.LinkObserved) {
		return BoardLinkError()
	}
	if _, used := s.boardLinkAliasAt(link.Alias, op.LinkObserved); used {
		return hiveLinkAliasError(link.Alias)
	}
	return nil
}

func (h HiveBoardLink) validAcceptance() bool {
	switch h.AcceptedBy {
	case HiveLinkLocalAdmin:
		return h.PolicyDigest == ""
	case HiveLinkPolicy:
		return lowerLinkHex(h.PolicyDigest, 32)
	default:
		return false
	}
}

func hiveLinkAliasError(alias string) error {
	return errf("E_LINK_ALIAS", "choose a different alias or revoke the old entry with dibs link revoke",
		"board alias %q is already in use", alias)
}

func linkRouteShape(route string) bool { return route != "" && len(route) <= 255 }

func (s *State) applyHiveLink(op *Op, now time.Time) (Result, []Event, error) {
	link := *op.BoardLink
	old, found := s.BoardLinks[link.ID]
	if (op.Kind == OpHiveLinkOffer && found) || old.Ready {
		return old.AdminResult(), nil, nil
	}
	hive := *link.Hive
	switch op.Kind {
	case OpHiveLinkOffer:
		s.pruneHiveLinks(now)
		if s.BoardLinks == nil {
			s.BoardLinks = make(map[string]BoardLink)
		}
	case OpHiveLinkAccept:
		hive.ReceiptSerial = s.Serial + 1
		link.Ready = true
	case OpHiveLinkConfirm:
		receipt := hive.ReceiptSerial
		link, hive = old, *old.Hive
		hive.ReceiptSerial = receipt
		link.Ready = true
	}
	link.Hive = &hive
	s.BoardLinks[link.ID] = link
	events := []Event{{Type: op.Kind, Data: map[string]any{"link_id": link.ID, "alias": link.Alias}}}
	s.finish(&events, now)
	return link.AdminResult(), events, nil
}

func (s *State) retainHiveLinkRevocation(link BoardLink, now time.Time) {
	if link.Hive != nil && now.Unix() < link.Hive.Offer.ExpiresAt {
		hive := *link.Hive
		hive.Revoked = true
		link.Hive, link.Ready, link.Alias, link.Remote = &hive, false, "", ""
		s.BoardLinks[link.ID] = link
	}
}
