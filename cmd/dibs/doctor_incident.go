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
		switch headers.Get(incidentfloor.CustodyHeader) {
		case "enrolled":
			d.ok("offline recovery custodian enrolled")
		case "successor-pending":
			d.warn("this replacement's backups cannot be used for another protected restore "+
				"until its successor signer is enrolled",
				"stop the board and export a ready receipt with dibd -incident-successor-ready; follow docs/HUB-MOVE.md")
		case "missing":
			d.warn("this protected board has no enrolled recovery custodian and cannot be restored",
				"enroll custody for the original protected installation using docs/HUB-MOVE.md")
		default:
			d.warn("the serving daemon did not verify its recovery custodian",
				"check the protected board's local authority and custody enrollment using docs/HUB-MOVE.md")
		}
		return
	}
	d.warn("this daemon does not report protected startup; old board copies are not fenced by an incident floor",
		"for incident recovery, use a service configured for protected startup and follow docs/HUB-MOVE.md")
}
