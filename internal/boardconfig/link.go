// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardconfig

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/agenxy/dibs/internal/boardlink"
	"github.com/agenxy/dibs/internal/core"
)

// LinkConfig enables a separate listener intended for a raw TCP forward.
type LinkConfig struct {
	Addr           string                  `toml:"addr"`
	Advertise      string                  `toml:"advertise"`
	AcceptFromHive string                  `toml:"accept_from_hive"`
	AcceptPeers    map[string]LinkPeerRule `toml:"accept_peer"`
}

// LinkPeerRule supplies the accepting board's local alias and return route.
type LinkPeerRule struct {
	Alias string `toml:"alias"`
	Via   string `toml:"via"`
}

// Authority is the endpoint printed for an operator on the other board.
func (c LinkConfig) Authority() string {
	if c.Advertise != "" {
		return c.Advertise
	}
	return c.Addr
}

// Validate checks bind and advertised authority independently.
func (c LinkConfig) Validate() error {
	if c.Addr == "" && c.Advertise == "" && c.AcceptFromHive == "" && len(c.AcceptPeers) == 0 {
		return nil
	}
	if !LoopbackAuthority(c.Addr) {
		return errors.New("[link] addr must be a literal loopback address and port, such as 127.0.0.1:4780")
	}
	if !boardlink.ValidAuthority(c.Authority()) {
		return errors.New("[link] advertise must name the peer-visible host:port, without a scheme or path")
	}
	return c.validateHivePolicy()
}

func (c LinkConfig) validateHivePolicy() error {
	if c.AcceptFromHive == "" && len(c.AcceptPeers) == 0 {
		return nil
	}
	if !core.ValidHiveIdentity(c.AcceptFromHive) || len(c.AcceptPeers) == 0 {
		return errors.New("[link] accept_from_hive requires the full hive ID from supgang --json status " +
			"and an accept_peer alias and via rule")
	}
	for _, node := range slices.Sorted(maps.Keys(c.AcceptPeers)) {
		rule := c.AcceptPeers[node]
		if !core.ValidHiveIdentity(node) || !core.ValidBoardLinkAlias(rule.Alias) || !boardlink.ValidAuthority(rule.Via) {
			return fmt.Errorf("[link] accept_peer %q requires a full node ID, lowercase alias and via host:port", node)
		}
	}
	return nil
}
