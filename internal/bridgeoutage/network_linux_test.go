// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package bridgeoutage

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/procexec"
)

// The reference decodes the kernel's separate proc route format, not a second
// copy of the netlink parser. No actual address bytes are logged or persisted.
func TestLinuxNetworkMatchesKernelRouteFiles(t *testing.T) {
	table, err := ReadNetworkTable()
	if err != nil {
		t.Fatal("native link/route dump unavailable", err)
	}
	v4, err := os.ReadFile("/proc/net/route")
	if err != nil {
		t.Fatal(err)
	}
	v6, err := os.ReadFile("/proc/net/ipv6_route")
	if err != nil {
		t.Fatal(err)
	}
	reference, err := procDefaultRoutes(table.Interfaces, string(v4), string(v6))
	if err != nil {
		t.Fatal("independent kernel route-file comparison unavailable", err)
	}
	want := reference.Online()
	for _, iface := range table.Interfaces {
		t.Logf("interface=%s kind=%s up=%v running=%v v4=%v v6=%v",
			iface.Name, iface.Kind, iface.Up, iface.Running, iface.IPv4, iface.IPv6)
	}
	if got := NetworkAvailable(); got != want || table.Online() != want {
		t.Fatalf("native classifier=%v snapshot=%v independent-proc=%v", got, table.Online(), want)
	}
	t.Logf("native Linux classifier=%v independent-proc=%v (no address logging)", table.Online(), want)
}

func procDefaultRoutes(ifaces []NetworkInterface, v4, v6 string) (NetworkTable, error) {
	table := NetworkTable{Interfaces: ifaces}
	indices := map[string]int{}
	for _, iface := range ifaces {
		indices[iface.Name] = iface.Index
	}
	for _, line := range strings.Split(strings.TrimSpace(v4), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == "Iface" {
			continue
		}
		if len(fields) < 11 {
			return NetworkTable{}, errors.New("short IPv4 kernel route row")
		}
		if fields[1] != "00000000" || fields[7] != "00000000" {
			continue
		}
		r, err := procRoute(indices[fields[0]], 4, fields[3], fields[2])
		if err != nil {
			return NetworkTable{}, err
		}
		table.Routes = append(table.Routes, r)
	}
	for _, line := range strings.Split(strings.TrimSpace(v6), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 10 {
			return NetworkTable{}, errors.New("invalid IPv6 kernel route row")
		}
		if fields[0] != strings.Repeat("0", 32) || fields[1] != "00" || fields[3] != "00" {
			continue
		}
		r, err := procRoute(indices[fields[9]], 6, fields[8], fields[4])
		if err != nil {
			return NetworkTable{}, err
		}
		table.Routes = append(table.Routes, r)
	}
	return table, nil
}

func procRoute(index, family int, flags, gateway string) (NetworkRoute, error) {
	bits, err := strconv.ParseUint(flags, 16, 32)
	if err != nil {
		return NetworkRoute{}, errors.New("invalid kernel route flags")
	}
	return NetworkRoute{
		Index: index, Family: family, Default: true,
		Up: bits&1 != 0, Reject: bits&0x200 != 0,
		Gateway: bits&2 != 0 && strings.Trim(gateway, "0") != "",
	}, nil
}

func TestLinuxLoopbackOnlyNamespaceIsOffline(t *testing.T) {
	if os.Getenv("DIBS_TEST_OUTAGE_NETNS") == "1" {
		table, err := ReadNetworkTable()
		if err != nil {
			t.Fatal(err)
		}
		if len(table.Interfaces) != 1 || !table.Interfaces[0].Loopback || table.Interfaces[0].Name != "lo" {
			t.Fatal("fixture did not enter its new loopback-only network namespace")
		}
		if table.Online() || NetworkAvailable() {
			t.Fatal("loopback-only namespace counted as online")
		}
		t.Log("fresh loopback-only kernel namespace: offline")
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := procexec.Command(ctx, self, "-test.run=^TestLinuxLoopbackOnlyNamespaceIsOffline$", "-test.v")
	cmd.Env = append(os.Environ(), "DIBS_TEST_OUTAGE_NETNS=1")
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Cloneflags = syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET
	cmd.SysProcAttr.UidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}}
	cmd.SysProcAttr.GidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}}
	cmd.SysProcAttr.GidMappingsEnableSetgroups = false
	out, err := cmd.CombinedOutput()
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) ||
		errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.EINVAL) {
		t.Skipf("native network namespace unavailable; NOT proven: %v", err)
	}
	if err != nil {
		t.Fatalf("fresh network namespace: %v %s", err, out)
	}
	t.Log(string(out))
}

func TestLinuxKernelWireDefaultAndVirtualKind(t *testing.T) {
	link := make([]byte, syscall.SizeofIfInfomsg)
	binary.NativeEndian.PutUint16(link[2:4], 1)
	binary.NativeEndian.PutUint32(link[4:8], 2)
	binary.NativeEndian.PutUint32(link[8:12], syscall.IFF_UP|syscall.IFF_RUNNING)
	link = append(link, nativeAttr(syscall.IFLA_IFNAME, []byte("eth0\x00"))...)
	for _, kind := range []string{"", "bridge", "tun", "veth"} {
		row := append([]byte(nil), link...)
		if kind != "" {
			row = append(row, nativeAttr(syscall.IFLA_LINKINFO, nativeAttr(1, []byte(kind+"\x00")))...)
		}
		iface, err := linuxInterface(row)
		if err != nil {
			t.Fatal(err)
		}
		iface.IPv4 = true
		wire := make([]byte, syscall.SizeofRtMsg)
		wire[0], wire[4], wire[7] = syscall.AF_INET, syscall.RT_TABLE_MAIN, syscall.RTN_UNICAST
		index := make([]byte, 4)
		binary.NativeEndian.PutUint32(index, 2)
		wire = append(wire, nativeAttr(syscall.RTA_OIF, index)...)
		wire = append(wire, nativeAttr(syscall.RTA_GATEWAY, []byte{192, 0, 2, 1})...)
		r, err := linuxRoute(wire)
		if err != nil {
			t.Fatal(err)
		}
		if got := (NetworkTable{Interfaces: []NetworkInterface{iface}, Routes: []NetworkRoute{r}}).Online(); got != (kind == "") {
			t.Fatal("native wire kind failed policy", kind, got)
		}
		wire[1] = 1
		if split, err := linuxRoute(wire); err != nil || split.Default {
			t.Fatal("split /1 route became a default", split, err)
		}
	}
	if _, err := linuxInterface(link[:8]); err == nil {
		t.Fatal("accepted short interface record")
	}
	if _, err := linuxRoute([]byte{0}); err == nil {
		t.Fatal("accepted short route record")
	}
	if _, err := networkAttrs([]byte{255, 255, 1, 0}); err == nil {
		t.Fatal("accepted malformed native attribute")
	}
}

func nativeAttr(kind uint16, value []byte) []byte {
	n := 4 + len(value)
	wire := make([]byte, (n+3)&^3)
	binary.NativeEndian.PutUint16(wire[:2], uint16(n))
	binary.NativeEndian.PutUint16(wire[2:4], kind)
	copy(wire[4:], value)
	return wire
}
