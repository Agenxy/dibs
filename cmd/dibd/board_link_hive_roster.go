// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"sync"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/supgang"
)

type hiveRoster struct {
	hiveID   string
	local    supgang.Peer
	peers    []supgang.Peer
	observed time.Time
}

func readHiveRoster(ctx context.Context) (hiveRoster, error) {
	info, err := supgang.Status(ctx)
	if err != nil {
		return hiveRoster{}, &core.Error{
			Code: "E_LINK_DISCOVERY", Msg: err.Error(),
			Hint: "check supgang status, or use dibs link create and dibs link accept to exchange a code",
		}
	}
	if !core.ValidHiveIdentity(info.HiveID) || info.Service != "running" {
		return hiveRoster{}, liveHiveHint()
	}
	local, peers, err := supgang.Peers(ctx)
	if err != nil {
		return hiveRoster{}, &core.Error{
			Code: "E_LINK_DISCOVERY", Msg: err.Error(),
			Hint: "check supgang peers, or use dibs link create and dibs link accept to exchange a code",
		}
	}
	if !local.ServicesKnown || local.Status != "running" || local.Connected == nil ||
		!*local.Connected || local.NodeID != info.NodeID {
		return hiveRoster{}, liveHiveHint()
	}
	return hiveRoster{hiveID: info.HiveID, local: local, peers: peers, observed: time.Now().UTC()}, nil
}

func liveHiveHint() *core.Error {
	return &core.Error{
		Code: "E_LINK_DISCOVERY", Msg: "hive enrollment requires Supgang running with live signed service records",
		Hint: "check supgang status and dibs link discover, or use dibs link create and dibs link accept",
	}
}

func (r hiveRoster) signedPeer(node string) (supgang.Peer, supgang.Service, bool) {
	var found supgang.Peer
	for _, peer := range r.peers {
		if peer.NodeID != node {
			continue
		}
		if found.NodeID != "" || peer.Status != "fresh" || peer.Connected == nil {
			return supgang.Peer{}, supgang.Service{}, false
		}
		found = peer
	}
	advert, ok := found.LinkService(r.observed)
	return found, advert, ok
}

func (r hiveRoster) verifyPair(localNode, localPin, peerNode, peerPin string) (core.HiveLinkEvidence, bool) {
	localAdvert, localOK := r.local.LinkService(r.observed)
	peer, peerAdvert, peerOK := r.signedPeer(peerNode)
	if !localOK || !peerOK || r.local.NodeID != localNode ||
		localAdvert.KeyPin != localPin || peerAdvert.KeyPin != peerPin {
		return core.HiveLinkEvidence{}, false
	}
	return core.HiveLinkEvidence{
		HiveID: r.hiveID, LocalGeneration: r.local.Generation, LocalSequence: r.local.Sequence,
		PeerGeneration: peer.Generation, PeerSequence: peer.Sequence,
		ObservedAt: r.observed, RecordsExpireAt: min(r.local.ExpiresAt, peer.ExpiresAt),
	}, true
}

// Peer requests may present any certificate. Permit one refresh in flight
// and briefly reuse both results, including failure, to bound CLI execution.
type hiveRosterCache struct {
	load   func(context.Context) (hiveRoster, error)
	probes chan struct{}
	mu     sync.Mutex
	until  time.Time
	value  hiveRoster
	err    error
}

func (c *hiveRosterCache) read(ctx context.Context) (hiveRoster, error) {
	if !c.mu.TryLock() {
		return hiveRoster{}, liveHiveHint()
	}
	defer c.mu.Unlock()
	if time.Now().Before(c.until) {
		return c.value, c.err
	}
	c.value, c.err = c.load(ctx)
	c.until = time.Now().Add(time.Second)
	return c.value, c.err
}
