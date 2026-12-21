// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package bridgeoutage

import (
	"encoding/binary"
	"errors"
	"net"
	"strings"
	"syscall"
)

// ReadNetworkTable asks the local kernel for link and route dumps. NETLINK_ROUTE
// is local IPC, not an IP packet, and no executable or external probe is used.
func ReadNetworkTable() (NetworkTable, error) {
	links, err := syscall.NetlinkRIB(syscall.RTM_GETLINK, syscall.AF_UNSPEC)
	if err != nil {
		return NetworkTable{}, err
	}
	routes, err := syscall.NetlinkRIB(syscall.RTM_GETROUTE, syscall.AF_UNSPEC)
	if err != nil {
		return NetworkTable{}, err
	}
	table, err := linuxNetworkTable(links, routes)
	if err == nil {
		err = interfaceAddresses(table.Interfaces)
	}
	return table, err
}

func linuxNetworkTable(links, routes []byte) (NetworkTable, error) {
	linkMessages, err := syscall.ParseNetlinkMessage(links)
	if err != nil {
		return NetworkTable{}, err
	}
	routeMessages, err := syscall.ParseNetlinkMessage(routes)
	if err != nil {
		return NetworkTable{}, err
	}
	var table NetworkTable
	for _, message := range linkMessages {
		if message.Header.Type != syscall.RTM_NEWLINK {
			continue
		}
		iface, err := linuxInterface(message.Data)
		if err != nil {
			return NetworkTable{}, err
		}
		table.Interfaces = append(table.Interfaces, iface)
	}
	for _, message := range routeMessages {
		if message.Header.Type != syscall.RTM_NEWROUTE {
			continue
		}
		r, err := linuxRoute(message.Data)
		if err != nil {
			return NetworkTable{}, err
		}
		if r.Default {
			table.Routes = append(table.Routes, r)
		}
	}
	return table, nil
}

func linuxInterface(data []byte) (NetworkInterface, error) {
	if len(data) < syscall.SizeofIfInfomsg {
		return NetworkInterface{}, errors.New("short local link record")
	}
	flags := binary.NativeEndian.Uint32(data[8:12])
	iface := NetworkInterface{
		Index: int(binary.NativeEndian.Uint32(data[4:8])),
		Kind:  "unknown", Up: flags&syscall.IFF_UP != 0, Running: flags&syscall.IFF_RUNNING != 0,
		Loopback: flags&syscall.IFF_LOOPBACK != 0, PointPeer: flags&syscall.IFF_POINTOPOINT != 0,
	}
	if binary.NativeEndian.Uint16(data[2:4]) == 1 { // ARPHRD_ETHER; kind below can revoke this
		iface.Kind = "ethernet"
	}
	attrs, err := networkAttrs(data[syscall.SizeofIfInfomsg:])
	if err != nil {
		return NetworkInterface{}, err
	}
	iface.Name = strings.TrimRight(string(attrs[syscall.IFLA_IFNAME]), "\x00")
	if nested, ok := attrs[syscall.IFLA_LINKINFO]; ok {
		info, err := networkAttrs(nested)
		if err != nil {
			return NetworkInterface{}, err
		}
		if kind := strings.TrimRight(string(info[1]), "\x00"); kind != "" { // IFLA_INFO_KIND
			iface.Kind = kind
		}
	}
	return iface, nil
}

func linuxRoute(data []byte) (NetworkRoute, error) {
	if len(data) < syscall.SizeofRtMsg {
		return NetworkRoute{}, errors.New("short local route record")
	}
	r := NetworkRoute{}
	switch data[0] {
	case syscall.AF_INET:
		r.Family = 4
	case syscall.AF_INET6:
		r.Family = 6
	}
	// Main-table unicast /0 only; policy-only, reject and special routes do not
	// establish a direct default. Neither a VPN's split /1 nor a LAN /24 is /0.
	r.Default = r.Family != 0 && data[1] == 0 && data[2] == 0
	r.Up, r.Reject = data[7] == syscall.RTN_UNICAST, data[7] != syscall.RTN_UNICAST
	attrs, err := networkAttrs(data[syscall.SizeofRtMsg:])
	if err != nil {
		return NetworkRoute{}, err
	}
	table := uint32(data[4])
	if extended, exists := attrs[syscall.RTA_TABLE]; exists {
		if len(extended) != 4 {
			return NetworkRoute{}, errors.New("invalid native route table id")
		}
		table = binary.NativeEndian.Uint32(extended)
	}
	r.Default = r.Default && table == syscall.RT_TABLE_MAIN
	if out := attrs[syscall.RTA_OIF]; len(out) == 4 {
		r.Index = int(binary.NativeEndian.Uint32(out))
	}
	r.Gateway = nativeIPGateway(r.Family, attrs[syscall.RTA_GATEWAY])
	return r, nil
}

func nativeIPGateway(family int, raw []byte) bool {
	gateway := net.IP(raw)
	validSize := family == 4 && len(gateway) == 4 || family == 6 && len(gateway) == 16
	return validSize && !gateway.IsUnspecified() && !gateway.IsLoopback() && !gateway.IsMulticast()
}

func networkAttrs(data []byte) (map[uint16][]byte, error) {
	attrs := map[uint16][]byte{}
	for len(data) != 0 {
		if len(data) < 4 {
			return nil, errors.New("short local route attribute")
		}
		n := int(binary.NativeEndian.Uint16(data[:2]))
		aligned := (n + 3) &^ 3
		if n < 4 || aligned > len(data) {
			return nil, errors.New("invalid local route attribute")
		}
		kind := binary.NativeEndian.Uint16(data[2:4]) & 0x3fff
		attrs[kind], data = data[4:n], data[aligned:]
	}
	return attrs, nil
}
