// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"path/filepath"
	"runtime"
	"strings"

	"github.com/agenxy/dibs/internal/paths"
)

func appForServiceUnit(unit string) string {
	if runtime.GOOS == "darwin" && strings.HasSuffix(unit, string(filepath.Separator)+appServiceRelative) {
		return strings.TrimSuffix(unit, string(filepath.Separator)+appServiceRelative)
	}
	return ""
}

func installedAppService() (unit, daemon string) {
	if runtime.GOOS != "darwin" {
		return "", ""
	}
	if _, found, err := paths.PinnedService(); err != nil || !found {
		return "", ""
	}
	if owner, err := readServiceOwner(); err == nil && owner != "" {
		return filepath.Join(owner, appServiceRelative), filepath.Join(owner, "Contents", "MacOS", "dibd")
	}
	installed, err := daemonPath()
	if err != nil {
		return "", ""
	}
	app, err := pairedServiceApp(installed)
	if err != nil || app == "" {
		return "", ""
	}
	return filepath.Join(app, appServiceRelative), filepath.Join(app, "Contents", "MacOS", "dibd")
}

func checkAppService(ok reportFn, warn, bad fixFn, serving bool) {
	unit, _ := installedAppService()
	if unit == "" {
		return
	}
	if !checkAppServiceOwner(unit, warn) {
		return
	}
	checkOwnedAppService(unit, ok, warn, bad, serving)
}

func checkAppServiceOwner(unit string, warn fixFn) bool {
	installed, err := daemonPath()
	if err != nil {
		warn("cannot inspect this installed service copy", err.Error())
		return false
	}
	candidate, err := pairedServiceApp(installed)
	if err != nil {
		warn("cannot inspect this installed service copy", err.Error())
		return false
	}
	if candidate != appForServiceUnit(unit) {
		warn("Dibs service belongs to another installed copy",
			"selected service owner: "+appForServiceUnit(unit)+"; this copy: "+candidate+
				"; no ServiceManagement call was made. Run configure --service from the intended installed copy "+
				"to explicitly change owner")
		return false
	}
	if err := requireServiceOwner(appForServiceUnit(unit)); err != nil {
		warn("Dibs background service owner is not this installed copy", err.Error())
		return false
	}
	return true
}

func checkOwnedAppService(unit string, ok reportFn, warn, bad fixFn, serving bool) {
	if err := validateAppServicePayload(appForServiceUnit(unit)); err != nil {
		warn("Dibs background service payload is incomplete or invalid", err.Error())
		return
	}
	// Inspect the loaded job even if BTM has already garbage-collected its
	// record. Do this before querying authorization, which is not liveness.
	if job := observeAppServiceLaunch(); job.known && !job.absent && job.pid == 0 && job.state == "spawn failed" {
		bad("Dibs background service job is spawn failed", failedAppServiceRepair)
		return
	}
	status, err := appServiceCall(appForServiceUnit(unit), "status")
	if err != nil {
		warn("cannot inspect Dibs background service", err.Error())
		return
	}
	switch status.Status {
	case "enabled":
		ok("Dibs background service is enabled")
	case "requires-approval":
		warn("Dibs background service requires approval", serviceApprovalError().Error())
	case "not-found", "not-registered":
		reportMissingService("Dibs background service is not registered", serving, warn, bad)
	default:
		warn("Dibs background service is "+status.Status, "run dibs configure --service to enable the installed "+
			"app's service")
	}
}
