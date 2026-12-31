// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/boardlink"
	"github.com/agenxy/dibs/internal/core"
)

func (s linkService) receiveHiveOffer(w http.ResponseWriter, r *http.Request, peerPin string) {
	var offer core.HiveLinkOffer
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&offer) != nil || decoder.Decode(new(any)) != io.EOF || !offer.Valid() ||
		offer.SourcePin != peerPin || offer.TargetPin != s.identity.Pin ||
		offer.ID() != r.Header.Get(boardlink.Header) {
		writeLinkPeerResult(w, nil, core.BoardLinkError())
		return
	}
	result, err := s.admitHivePeer(r.Context(), offer)
	writeLinkPeerResult(w, result, err)
}

func (s linkService) admitHivePeer(ctx context.Context, offer core.HiveLinkOffer) (core.Result, error) {
	id := offer.ID()
	receipt, err := s.eng.HiveLinkReceipt(ctx, id, offer.SourcePin)
	if err == nil && receipt["receipt_serial"] != uint64(0) {
		return receipt, nil
	}
	now, known := s.eng.AccessTime()
	expiry := time.Unix(offer.ExpiresAt, 0)
	if !known || !now.Before(expiry) || expiry.After(now.Add(core.HiveLinkOfferLife)) {
		return nil, core.BoardLinkError()
	}
	roster, err := s.hive.read(ctx)
	if err != nil {
		return nil, core.BoardLinkError()
	}
	evidence, ok := roster.verifyPair(offer.TargetNode, offer.TargetPin, offer.SourceNode, offer.SourcePin)
	if !ok {
		return nil, core.BoardLinkError()
	}
	link := core.BoardLink{
		ID: id, PeerPin: offer.SourcePin, Hive: &core.HiveBoardLink{Offer: offer, Evidence: evidence},
	}
	if _, err := s.eng.WriteBoardLink(ctx, core.OpHiveLinkOffer, link); err != nil {
		return nil, core.BoardLinkError()
	}
	s.tryHivePolicy(ctx, roster, link)
	return s.eng.HiveLinkReceipt(ctx, id, offer.SourcePin)
}

func (s linkService) tryHivePolicy(ctx context.Context, roster hiveRoster, link core.BoardLink) {
	node := link.Hive.Offer.SourceNode
	rule, allowed := s.cfg.AcceptPeers[node]
	if s.cfg.AcceptFromHive != roster.hiveID || !allowed {
		return
	}
	select {
	case s.hive.probes <- struct{}{}:
		defer func() { <-s.hive.probes }()
	default:
		return
	}
	link.Alias, link.Remote = rule.Alias, rule.Via
	fields := strings.Join([]string{"dibs-hive-policy/v1", roster.hiveID, node, rule.Alias, rule.Via}, "\x00")
	digest := sha256.Sum256([]byte(fields))
	if _, err := s.admitHiveAcceptance(ctx, roster, link, core.HiveLinkPolicy, hex.EncodeToString(digest[:])); err != nil {
		// The proposal remains pending. The receiving admin can diagnose the
		// selected route or accept it explicitly with a working local route.
		slog.Debug("hive link remains pending after policy check", "generation", link.ID, "err", err)
	}
}
