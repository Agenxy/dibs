// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"net/http"

	"github.com/agenxy/dibs/internal/incidentfloor"
)

func (d *diagnosis) checkIncidentProtection(headers http.Header) {
	if headers.Get(incidentfloor.ModeHeader) == "protected" {
		d.ok("protected startup verified by the serving daemon")
		return
	}
	d.warn("this daemon does not report protected startup; old board copies are not fenced by an incident floor",
		"for incident recovery, use a service configured for protected startup and follow docs/HUB-MOVE.md")
}
