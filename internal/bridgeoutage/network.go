// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package bridgeoutage

import (
	"errors"
	"net"
	"strings"
)

// NetworkTable is a privacy-minimized local OS observation. No address, MAC,
// gateway, DNS name or traffic is retained; booleans describe only its scope.
type NetworkTable struct {
	Interfaces []NetworkInterface
	Routes     []NetworkRoute
}

// NetworkInterface contains the facts used by the production classifier.
type NetworkInterface struct {
	Index                            int
	Name, Kind                       string
	Up, Running, Loopback, PointPeer bool
	HasAddress, IPv4, IPv6           bool
}

// NetworkRoute contains only default-route eligibility, not its destination.
type NetworkRoute struct {
	Index, Family    int
	Up, Reject       bool
	Default, Gateway bool
}

// Online requires native observations to establish a usable direct default
// route. It is not proof that a remote host or the Internet can be reached.
func (table NetworkTable) Online() bool {
	for _, r := range table.Routes {
		if !r.Default || !r.Up || r.Reject || !r.Gateway {
			continue
		}
		for _, iface := range table.Interfaces {
			if r.Index == iface.Index && iface.direct() && iface.hasFamily(r.Family) {
				return true
			}
		}
	}
	return false
}

func (iface NetworkInterface) direct() bool {
	return iface.Up && iface.Running && !iface.Loopback && !iface.PointPeer &&
		iface.Kind == "ethernet" && !virtualInterfaceName(iface.Name)
}

func (iface NetworkInterface) hasFamily(family int) bool {
	return family == 4 && iface.IPv4 || family == 6 && iface.IPv6
}

// NetworkAvailable reads local kernel state only. Unreadable or unsupported
// state suppresses outage alerts, never coordination or reconnect attempts.
func NetworkAvailable() bool {
	table, err := ReadNetworkTable()
	return err == nil && table.Online()
}

func interfaceAddresses(ifaces []NetworkInterface) error {
	current, err := net.Interfaces()
	if err != nil {
		return err
	}
	byIndex := map[int]net.Interface{}
	for _, iface := range current {
		byIndex[iface.Index] = iface
	}
	for i := range ifaces {
		iface, found := byIndex[ifaces[i].Index]
		if !found || iface.Name != ifaces[i].Name {
			return errors.New("local interface changed while reading route table")
		}
		addresses, err := iface.Addrs()
		if err != nil {
			return err
		}
		for _, address := range addresses {
			ip, _, err := net.ParseCIDR(address.String())
			if err != nil {
				return err
			}
			ifaces[i].HasAddress = true
			ifaces[i].noteIP(ip)
		}
	}
	return nil
}

func (iface *NetworkInterface) noteIP(ip net.IP) {
	if !ip.IsGlobalUnicast() {
		return
	}
	if ip.To4() != nil {
		iface.IPv4 = true
	} else {
		iface.IPv6 = true
	}
}

func virtualInterfaceName(name string) bool {
	for _, prefix := range []string{
		"awdl", "llw", "utun", "bridge", "vmnet", "vmenet", "vboxnet", "feth", "veth",
		"tun", "tap", "ipsec", "gif", "stf", "p2p",
	} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}
