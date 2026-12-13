// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import "github.com/agenxy/dibs/internal/antigravity"

func isAntigravityHarness(harness string) bool {
	return harness == antigravity.Harness || harness == antigravity.Client
}

func reportJoinedAntigravity(agents []boardAgent, installed, attached, capable bool, ok reportFn, warn fixFn) {
	if len(agents) == 0 {
		return
	}
	if !installed {
		warn("the Antigravity desktop app is unavailable on this joined machine",
			"install and run Antigravity here, then start dibs host-bridge in this join profile")
		return
	}
	if !attached {
		warn("the joined host bridge is detached",
			"start dibs host-bridge in this join profile")
		return
	}
	if !capable {
		warn("the attached host bridge did not advertise desktop input for Antigravity",
			"upgrade and start dibs host-bridge with this join profile")
		return
	}
	for _, a := range agents {
		if a.AntigravityWakeBound == nil || !*a.AntigravityWakeBound {
			warn("no verified conversation binding for Antigravity agent "+a.ID,
				"call check_in inside the desktop conversation on this joined machine")
			continue
		}
		ok("joined Antigravity desktop conversation recorded for " + a.ID)
	}
}

func reportAntigravityCoverage(b *boardView, hosts hubHosts, ok reportFn, warn fixFn) {
	if b == nil {
		return
	}
	for _, agent := range b.Agents {
		if agent.AntigravityWakeBound == nil || !wakeable(agent) {
			continue
		}
		if agent.Agent != nil && !hosts.isSelf(agent.Agent.HostID, b.HostID) {
			continue // joined-host coverage is measured on the destination
		}
		if *agent.AntigravityWakeBound {
			ok("Antigravity desktop conversation recorded for " + agent.ID)
			continue
		}
		warn("Antigravity has supplied no verified conversation for "+agent.ID,
			"check in through Dibs inside the Antigravity desktop conversation")
	}
}

func countsForConfiguredWake(a boardAgent) bool {
	return a.Kind == "persistent" && a.AntigravityWakeBound == nil && wakeable(a)
}

func disabledWakeRoutes(b *boardView) string {
	if b != nil {
		for _, a := range b.Agents {
			if a.AntigravityWakeBound != nil && *a.AntigravityWakeBound {
				return "socket and configured command wakes are disabled"
			}
		}
	}
	return "no wake route at all: [wake] sockets = false and no [wake.exec] command"
}
