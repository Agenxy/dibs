// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardconfig

import (
	"fmt"
	"net"
	"net/netip"
	"strconv"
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

// LoopbackAuthority recognizes the same concrete addresses on both ends of
// the TCP forward. It accepts neither a resolvable name nor an arbitrary port.
func LoopbackAuthority(authority string) bool {
	host, port, err := net.SplitHostPort(authority)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.IsLoopback() || ip.Zone() != "" {
		return false
	}
	n, err := strconv.ParseUint(port, 10, 16)
	return err == nil && n != 0 && strconv.FormatUint(n, 10) == port
}
