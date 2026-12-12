// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardconfig

import (
	"errors"

	"github.com/agenxy/dibs/internal/boardlink"
)

// LinkConfig enables a separate listener intended for a raw TCP forward.
type LinkConfig struct {
	Addr      string `toml:"addr"`
	Advertise string `toml:"advertise"`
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
	if c.Addr == "" && c.Advertise == "" {
		return nil
	}
	if !LoopbackAuthority(c.Addr) {
		return errors.New("[link] addr must be a literal loopback address and port, such as 127.0.0.1:4780")
	}
	if !boardlink.ValidAuthority(c.Authority()) {
		return errors.New("[link] advertise must name the peer-visible host:port, without a scheme or path")
	}
	return nil
}
