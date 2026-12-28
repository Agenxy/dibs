// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"net/http"
	"path/filepath"
	"runtime"

	"github.com/agenxy/dibs/internal/incidentfloor"
	"github.com/agenxy/dibs/internal/paths"
)

// Call only after authenticating the selected endpoint and matching its node.
// A header from a foreign listener is not this board's protection evidence.
func (d *diagnosis) checkSystemIncidentProtection(dir string, headers http.Header) {
	mode := headers.Get(incidentfloor.ModeHeader)
	switch mode {
	case "protected":
		d.checkIncidentProtection(headers)
	case "legacy":
		d.warn("serving system daemon reports ordinary startup; old board copies are not fenced by an incident floor",
			"use a reviewed protected system plan after preparing its board; see docs/HUB-MOVE.md")
	default:
		d.warn("serving system daemon startup protection not checked",
			"the authenticated endpoint did not report a recognized startup mode; do not assume ordinary or protected")
	}
	p, err := readSystemServiceFile(filepath.Join(systemLaunchDaemons, systemServiceLabel+".plist"), false)
	if runtime.GOOS == "linux" {
		p, err = readSystemdServiceFile(filepath.Join(systemdSystemUnits, systemServiceLabel+".service"), false)
	}
	if err != nil || paths.Canonical(p.dir) != paths.Canonical(dir) {
		d.warn("system service-file startup protection not checked",
			"the selected board's reviewed server plan could not be read and matched; inspect it without changing services")
		return
	}
	if p.requireIncidentFloor && mode != "protected" {
		d.bad("system startup protection differs from service file: protected startup is required but not verified",
			"administrator: compare the exact loaded job and authenticated daemon with the reviewed protected system file; "+
				"do not bootstrap an ordinary copy")
	} else if !p.requireIncidentFloor && mode == "protected" {
		d.bad("system startup protection differs from service file: "+
			"daemon is protected but the file selects ordinary startup",
			"administrator: retain protected startup in the reviewed system file before the next restart; "+
				"do not remove the incident record")
	}
}
