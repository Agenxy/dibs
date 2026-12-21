// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package bridgeoutage

import (
	"encoding/binary"
	"testing"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

func TestDarwinRouteUseCounterIsNotAReadFailure(t *testing.T) {
	m := &route.RouteMessage{
		Version: unix.RTM_VERSION, Type: unix.RTM_GET, Index: 14,
		Flags: unix.RTF_UP | unix.RTF_GATEWAY, Addrs: []route.Addr{
			unix.RTAX_DST: &route.Inet4Addr{}, unix.RTAX_NETMASK: &route.Inet4Addr{},
			unix.RTAX_GATEWAY: &route.Inet4Addr{IP: [4]byte{192, 0, 2, 1}},
		},
	}
	wire, err := m.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	// Darwin rt_msghdr: errno at24, use counter at28. The pinned x/net
	// RouteMessage.Err incorrectly reads28; the real Pro default had use>0.
	binary.NativeEndian.PutUint32(wire[24:28], 0)
	binary.NativeEndian.PutUint32(wire[28:32], 10684925)
	table, err := darwinNetworkTable(nil, wire)
	if err != nil || len(table.Routes) != 1 || table.Routes[0].Index != 14 || !table.Routes[0].Gateway {
		t.Fatal("native route-use counter discarded a valid default", table, err)
	}
	binary.NativeEndian.PutUint32(wire[24:28], 1)
	if table, err := darwinNetworkTable(nil, wire); err == nil || table.Online() {
		t.Fatal("a true native error did not fail closed", table, err)
	}
}

// Diagnostic facts for /0 candidates only, never actual address bytes.
func TestReadOnlyDarwinDefaultRouteShape(t *testing.T) {
	rib, err := route.FetchRIB(unix.AF_UNSPEC, route.RIBTypeRoute, 0)
	if err != nil {
		t.Fatal(err)
	}
	messages, err := route.ParseRIB(route.RIBTypeRoute, rib)
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range messages {
		m, ok := msg.(*route.RouteMessage)
		if !ok || len(m.Addrs) <= unix.RTAX_NETMASK {
			continue
		}
		family, dst := darwinRouteIP(m.Addrs[unix.RTAX_DST])
		if family == 0 || !dst.IsUnspecified() {
			continue
		}
		_, mask := darwinRouteIP(m.Addrs[unix.RTAX_NETMASK])
		t.Logf("index=%d family=%d flags=%x xnetUseAsErr=%v maskType=%T maskZero=%v nextHopType=%T",
			m.Index, family, m.Flags, m.Err, m.Addrs[unix.RTAX_NETMASK], mask != nil && mask.IsUnspecified(),
			m.Addrs[unix.RTAX_GATEWAY])
	}
}
