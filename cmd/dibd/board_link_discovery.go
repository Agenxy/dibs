// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"net"
	"slices"
	"strconv"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/supgang"
)

type linkCandidate struct {
	NodeID              string   `json:"node_id"`
	Name                string   `json:"name"`
	Port                int      `json:"port"`
	KeyPin              string   `json:"key_pin"`
	ExpiresAt           int64    `json:"expires_at"`
	AdvertisedEndpoints []string `json:"advertised_endpoints"`
}

func (s linkService) discoverLinkPeers(ctx context.Context) (core.Result, error) {
	self, peers, err := supgang.Peers(ctx)
	if err != nil {
		return nil, &core.Error{
			Code: "E_LINK_DISCOVERY", Msg: err.Error(),
			Hint: "check supgang peers, or use dibs link create and dibs link accept to exchange a code",
		}
	}
	if !self.ServicesKnown {
		return nil, &core.Error{
			Code: "E_LINK_DISCOVERY", Msg: "this Supgang cannot list service advertisements",
			Hint: "upgrade Supgang, or use dibs link create and dibs link accept to exchange a code",
		}
	}
	now := time.Now()
	candidates := make([]linkCandidate, 0)
	for _, peer := range peers {
		if advert, ok := peer.LinkService(now); ok && peer.Status == "fresh" && peer.NodeID != self.NodeID {
			candidates = append(candidates, linkCandidate{
				NodeID: peer.NodeID, Name: peer.Name, Port: advert.Port, KeyPin: advert.KeyPin,
				ExpiresAt: peer.ExpiresAt, AdvertisedEndpoints: linkEndpointClaims(peer, advert),
			})
		}
	}
	return core.Result{
		"candidates": candidates, "live_roster": self.Status == "running" && self.Connected != nil,
		"reachability": "unverified",
	}, nil
}

// Supgang's address carries its own QUIC port. A link claim uses that host
// with the distinct advertised [link] service port.
func linkEndpointClaims(peer supgang.Peer, advert supgang.Service) []string {
	port := strconv.Itoa(advert.Port)
	claims := make([]string, 0, len(peer.Candidates))
	for _, candidate := range peer.Candidates {
		host, _, err := net.SplitHostPort(candidate.Address)
		if err == nil && host != "" {
			endpoint := net.JoinHostPort(host, port)
			if !slices.Contains(claims, endpoint) {
				claims = append(claims, endpoint)
			}
		}
	}
	return claims
}
