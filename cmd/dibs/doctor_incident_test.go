// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/incidentfloor"
)

func TestDoctorReportsWhetherDaemonProtectsIncidentFloor(t *testing.T) {
	for _, mode := range []string{"", "legacy", "protected"} {
		t.Run(mode, func(t *testing.T) {
			d := &diagnosis{json: true}
			headers := http.Header{}
			if mode != "" {
				headers.Set(incidentfloor.ModeHeader, mode)
			}
			d.checkIncidentProtection(headers)
			if mode == "protected" {
				if d.warns != 0 || len(d.checks) != 1 || d.checks[0].Level != "ok" {
					t.Fatalf("verified protected status missing: %+v", d.checks)
				}
			} else if d.warns != 1 || !strings.Contains(d.checks[0].What, "old board copies") {
				t.Fatalf("legacy protection limit missing: %+v", d.checks)
			}
		})
	}
}
