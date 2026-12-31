// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardconfig

import (
	"fmt"
	"net"
	"net/netip"
	"strconv"

	xport "github.com/agenxy/dibs/internal/transport"
)

// JoinConfig opts into the HTTPS listener intended for a loopback TCP forward.
type JoinConfig struct {
	Addr string `toml:"addr"`
}

// JoinTLSName is the service name verified with the pinned board CA. It does
// not serve as a dial address or require a DNS record.
const JoinTLSName = "dibs-join.invalid"

// JoinCertFile is the managed join leaf and its board CA, in serving order.
const JoinCertFile = "tls-join-cert.pem"

// JoinKeyFile holds the private key for the managed join leaf.
const JoinKeyFile = "tls-join-key.pem"

// JoinAddrError identifies an unsafe or invalid configured join address.
type JoinAddrError struct{ Addr string }

func (e *JoinAddrError) Error() string {
	return fmt.Sprintf("[join] addr %q must be a literal loopback IP with a port from 1 to 65535; "+
		"use 127.0.0.1:4779 or [::1]:4779", e.Addr)
}

// Validate permits a disabled listener or a concrete loopback address.
func (c JoinConfig) Validate() error {
	if c.Addr == "" {
		return nil
	}
	if !LoopbackAuthority(c.Addr) {
		return &JoinAddrError{Addr: c.Addr}
	}
	return nil
}

// LoopbackAuthority requires a literal, unzoned loopback IP and a numeric port.
// It applies to both invitation-only forwards and joined-host TLS forwards.
func LoopbackAuthority(address string) bool {
	return xport.IsLoopback(address) && literalIPAuthority(address)
}

// Scope is decided by transport.IsLoopback above. This checks only spelling
// and the port: a literal IP without a zone, and an explicit numeric port.
func literalIPAuthority(address string) bool {
	host, port, err := net.SplitHostPort(address)
	ip, ipErr := netip.ParseAddr(host)
	number, portErr := strconv.Atoi(port)
	return err == nil && ipErr == nil && ip.Zone() == "" &&
		portErr == nil && number >= 1 && number <= 65535
}
