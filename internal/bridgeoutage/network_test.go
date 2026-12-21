// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package bridgeoutage

import (
	"encoding/json"
	"os"
	"testing"
)

// Output contains eligibility bits, never IP/MAC/gateway addresses. It is an
// observation, not an online assertion: offline hosts are allowed to be offline.
func TestReadOnlyNativeNetworkTable(t *testing.T) {
	table, err := ReadNetworkTable()
	if err != nil {
		t.Fatal("cannot read local route/interface tables", err)
	}
	body, err := json.Marshal(table)
	if err != nil {
		t.Fatal(err)
	}
	t.Log("localNetworkAvailable", table.Online(), string(body))
}

func TestRecordedNetworkTablesNeedAUsableDirectDefault(t *testing.T) {
	for _, tc := range []struct {
		file string
		want bool
	}{
		{"mac-online", true},
		{"mac-pro-online", true},
		{"mac-awdl-llw-utun-only", false},
		{"mac-vm-bridge-only", false},
		{"linux-default", true},
		{"linux-no-default", false},
	} {
		t.Run(tc.file, func(t *testing.T) {
			body, err := os.ReadFile("testdata/" + tc.file + ".json")
			if err != nil {
				t.Fatal(err)
			}
			var table NetworkTable
			if err := json.Unmarshal(body, &table); err != nil {
				t.Fatal(err)
			}
			if got := table.Online(); got != tc.want {
				t.Fatalf("real classifier=%v want%v, table=%+v", got, tc.want, table)
			}
		})
	}
}

func TestDefaultRouteEligibilityRejectsUnknownAndDisconnectedFacts(t *testing.T) {
	iface := NetworkInterface{Index: 2, Name: "en0", Kind: "ethernet", Up: true, Running: true, IPv4: true}
	route := NetworkRoute{Index: 2, Family: 4, Up: true, Default: true, Gateway: true}
	for _, cause := range []string{
		"down", "no-carrier", "loopback", "point-peer", "unknown-kind", "bridge-kind",
		"tunnel-name", "link-local-only", "family-mismatch", "route-down", "not-default", "no-gateway", "reject", "wrong-interface",
	} {
		t.Run(cause, func(t *testing.T) {
			i, r := iface, route
			switch cause {
			case "down":
				i.Up = false
			case "no-carrier":
				i.Running = false
			case "loopback":
				i.Loopback = true
			case "point-peer":
				i.PointPeer = true
			case "unknown-kind":
				i.Kind = "unknown"
			case "bridge-kind":
				i.Kind = "bridge"
			case "tunnel-name":
				i.Name = "utun999"
			case "link-local-only":
				i.HasAddress, i.IPv4 = true, false
			case "family-mismatch":
				r.Family = 6
			case "route-down":
				r.Up = false
			case "not-default":
				r.Default = false
			case "no-gateway":
				r.Gateway = false
			case "reject":
				r.Reject = true
			case "wrong-interface":
				r.Index = 99
			}
			if (NetworkTable{Interfaces: []NetworkInterface{i}, Routes: []NetworkRoute{r}}).Online() {
				t.Fatal("ineligible native fact allowed outage spending", cause)
			}
		})
	}
	iface.IPv6, route.Family = true, 6
	if !(NetworkTable{Interfaces: []NetworkInterface{iface}, Routes: []NetworkRoute{route}}).Online() {
		t.Fatal("usable IPv6 default was not accepted")
	}
}
