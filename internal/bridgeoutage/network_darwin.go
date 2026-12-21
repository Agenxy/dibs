// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package bridgeoutage

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

// ReadNetworkTable uses read-only sysctl RIBs; it opens no routing socket,
// emits no packet and spawns no executable. Interface addresses stay local.
func ReadNetworkTable() (NetworkTable, error) {
	links, err := route.FetchRIB(unix.AF_UNSPEC, route.RIBTypeInterface, 0)
	if err != nil {
		return NetworkTable{}, err
	}
	routes, err := route.FetchRIB(unix.AF_UNSPEC, route.RIBTypeRoute, 0)
	if err != nil {
		return NetworkTable{}, err
	}
	table, err := darwinNetworkTable(links, routes)
	if err == nil {
		err = interfaceAddresses(table.Interfaces)
	}
	return table, err
}

func darwinNetworkTable(links, routes []byte) (NetworkTable, error) {
	if err := validateDarwinSnapshot(routes); err != nil {
		return NetworkTable{}, err
	}
	linkMessages, err := route.ParseRIB(route.RIBTypeInterface, links)
	if err != nil {
		return NetworkTable{}, err
	}
	routeMessages, err := route.ParseRIB(route.RIBTypeRoute, routes)
	if err != nil {
		return NetworkTable{}, err
	}
	table := NetworkTable{Interfaces: darwinInterfaces(linkMessages)}
	for _, message := range routeMessages {
		m, ok := message.(*route.RouteMessage)
		if !ok || len(m.Addrs) <= unix.RTAX_NETMASK {
			continue
		}
		// Err is decoded from rtm_use in pinned x/net; validateDarwinSnapshot
		// checked the real errno. The snapshot is not an operation response.
		family, dst := darwinRouteIP(m.Addrs[unix.RTAX_DST])
		_, mask := darwinRouteIP(m.Addrs[unix.RTAX_NETMASK])
		if family == 0 || !dst.IsUnspecified() || mask == nil || !mask.IsUnspecified() {
			continue
		}
		_, gateway := darwinRouteIP(m.Addrs[unix.RTAX_GATEWAY])
		table.Routes = append(table.Routes, NetworkRoute{
			Index: m.Index, Family: family, Default: true, Up: m.Flags&unix.RTF_UP != 0,
			Reject: m.Flags&(unix.RTF_REJECT|unix.RTF_BLACKHOLE) != 0,
			Gateway: m.Flags&unix.RTF_GATEWAY != 0 && gateway != nil &&
				!gateway.IsUnspecified() && !gateway.IsMulticast() && !gateway.IsLoopback(),
		})
	}
	return table, nil
}

func darwinInterfaces(linkMessages []route.Message) []NetworkInterface {
	var interfaces []NetworkInterface
	for _, message := range linkMessages {
		if m, ok := message.(*route.InterfaceMessage); ok {
			kind := "unknown"
			for _, sys := range m.Sys() {
				if metrics, ok := sys.(*route.InterfaceMetrics); ok && metrics.Type == unix.IFT_ETHER &&
					darwinDirectEthernetName(m.Name) {
					kind = "ethernet"
				}
			}
			interfaces = append(interfaces, NetworkInterface{
				Index: m.Index, Name: m.Name, Kind: kind, Up: m.Flags&unix.IFF_UP != 0,
				Running: m.Flags&unix.IFF_RUNNING != 0, Loopback: m.Flags&unix.IFF_LOOPBACK != 0,
				PointPeer: m.Flags&unix.IFF_POINTOPOINT != 0,
			})
		}
	}
	return interfaces
}

func validateDarwinSnapshot(data []byte) error {
	for len(data) != 0 {
		if len(data) < 36 {
			return errors.New("short native route snapshot header")
		}
		n := int(binary.NativeEndian.Uint16(data[:2]))
		if n < 36 || n > len(data) || data[2] != unix.RTM_VERSION || data[3] != unix.RTM_GET {
			return errors.New("unknown or malformed native route snapshot")
		}
		// Darwin SDK net/route.h: rtm_errno at24, rtm_use at28. XNU's
		// sysctl_dumpentry sets errno=0. A real nonzero value still fails closed.
		if code := binary.NativeEndian.Uint32(data[24:28]); code != 0 {
			return fmt.Errorf("native route snapshot reports error %d", code)
		}
		data = data[n:]
	}
	return nil
}

func darwinDirectEthernetName(name string) bool {
	// IFT_ETHER alone includes AWDL and software ethernet devices. Only the
	// ordinary en<N> hardware-facing family is classified here; unfamiliar
	// kinds remain unknown rather than guessing a virtual link is physical.
	suffix, ok := strings.CutPrefix(name, "en")
	if !ok || suffix == "" {
		return false
	}
	for _, digit := range suffix {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}

func darwinRouteIP(address route.Addr) (int, net.IP) {
	switch a := address.(type) {
	case *route.Inet4Addr:
		return 4, net.IP(a.IP[:])
	case *route.Inet6Addr:
		return 6, net.IP(a.IP[:])
	default:
		return 0, nil
	}
}
