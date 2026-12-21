// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"

	"github.com/agenxy/dibs/internal/localtransport"
)

func (d *diagnosis) auditLogUnits(dir string) {
	if runtime.GOOS != "darwin" {
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	for _, unit := range []struct{ path, refresh string }{
		{filepath.Join(home, "Library", "LaunchAgents", "org.agenxy.dibs.plist"), "dibs configure --service"},
		{
			filepath.Join(home, "Library", "LaunchAgents", "org.agenxy.dibs-bridge-"+bridgeUnitSlug(dir)+".plist"),
			"dibs host-bridge --service",
		},
	} {
		info, err := os.Lstat(unit.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !localtransport.OwnedRegularFile(info) || info.Size() > 1<<20 {
			d.bad("Dibs log unit cannot be inspected: "+unit.path,
				"inspect its ownership, links and file type before any refresh")
			continue
		}
		if !unitNames(unit.path, dir) {
			continue
		}
		fields, err := appServiceDictionary(unit.path)
		if err != nil {
			d.bad("Dibs log unit is unreadable: "+unit.path, "inspect its plist before refreshing; doctor has changed nothing")
			continue
		}
		for _, key := range []string{"StandardOutPath", "StandardErrorPath"} {
			if v, ok := fields[key]; ok && v != os.DevNull {
				d.warn("old launchd unit opens a data log before Dibs can protect it: "+unit.path,
					"with this profile's DIBS_DIR and verified DIBS_ADDR, run `"+unit.refresh+"`, then load the refreshed unit "+
						"using its printed unload/load steps. No automatic reload occurs; "+
						"disk inspection does not prove the loaded image.")
				break
			}
		}
	}
}
