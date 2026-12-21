// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"path/filepath"
	"runtime"

	"github.com/agenxy/dibs/internal/paths"
	xport "github.com/agenxy/dibs/internal/transport"
)

const failedAppServiceRepair = "run `dibs configure --service` from the intended installed copy " +
	"to repair its registration, then `dibs doctor` to verify the board; " +
	"enabled alone is not a running-service receipt, " +
	"and EX_CONFIG does not establish the cause"

// A remote refusal says nothing about this machine's service. Only inspect
// the loaded local job when the selected local profile is the service's pin.
// This path never invokes the notifier or ServiceManagement, or repairs it.
func appServiceReachHint() string {
	if runtime.GOOS != "darwin" || !xport.IsLoopback(hostPort(addr())) {
		return ""
	}
	selected, err := paths.SelectDir(false)
	if err != nil {
		return ""
	}
	joined, err := paths.JoinedHostProfile(selected.Dir)
	if err != nil || joined {
		return ""
	}
	pin, found, err := paths.PinnedService()
	if err != nil || !found || filepath.Clean(pin.Dir) != filepath.Clean(selected.Dir) {
		return ""
	}
	job := observeAppServiceLaunch()
	if job.known && !job.absent && job.pid == 0 && job.state == "spawn failed" {
		return "Local Dibs background service job is spawn failed; " + failedAppServiceRepair
	}
	return ""
}
