// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/engine"
)

func TestJoinedAntigravityDoctorUsesThisHostsBindingAndCapability(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DIBS_DIR", dir)
	host := hostID()
	for _, test := range []struct {
		name      string
		host      string
		installed bool
		capable   bool
		bound     bool
		want      string
		warn      bool
	}{
		{"desktop missing", host, false, true, true, "desktop app is unavailable", true},
		{"foreign bridge", host + "-other", true, true, true, "bridge is detached", true},
		{"legacy bridge", host, true, false, true, "did not advertise desktop input", true},
		{"moved seat", host, true, true, false, "no verified conversation binding", true},
		{"bound native seat", host, true, true, true, "desktop conversation recorded", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			row := agentRow("desktop-seat", "persistent", "antigravity")
			row.Agent.HostID = host
			row.AntigravityWakeBound = &test.bound
			hosts := hubHosts{bridges: []engine.HostBridgeInfo{{Host: test.host, Antigravity: test.capable}}}
			var notes, warnings []string
			checkJoinedWakeRoutesWithDesktop(dir, boardOf(row), hosts, test.installed, func(s string) { notes = append(notes, s) },
				func(s, fix string) {
					if fix == "" {
						t.Error("missing repair hint")
					}
					warnings = append(warnings, s)
				})
			got, other := notes, warnings
			if test.warn {
				got, other = warnings, notes
			}
			if len(got) != 1 || len(other) != 0 || !strings.Contains(got[0], test.want) {
				t.Fatalf("notes=%v warnings=%v, want %q", notes, warnings, test.want)
			}
		})
	}
}
