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
			if mode == "protected" {
				headers.Set(incidentfloor.CustodyHeader, "enrolled")
			}
			d.checkIncidentProtection(headers)
			if mode == "protected" {
				if d.warns != 0 || len(d.checks) != 2 || d.checks[0].Level != "ok" || d.checks[1].Level != "ok" {
					t.Fatalf("verified protected status missing: %+v", d.checks)
				}
			} else if d.warns != 1 || !strings.Contains(d.checks[0].What, "old board copies") {
				t.Fatalf("legacy protection limit missing: %+v", d.checks)
			}
		})
	}
}

func TestDoctorWarnsWhenProtectedCustodyIsMissingOrUnverified(t *testing.T) {
	for _, tc := range []struct{ status, want string }{
		{"missing", "has no enrolled recovery custodian"},
		{"successor-pending", "until its successor signer is enrolled"},
		{"unknown", "did not verify its recovery custodian"},
		{"", "did not verify its recovery custodian"},
	} {
		t.Run(tc.status, func(t *testing.T) {
			d := &diagnosis{json: true}
			headers := http.Header{}
			headers.Set(incidentfloor.ModeHeader, "protected")
			headers.Set(incidentfloor.CustodyHeader, tc.status)
			d.checkIncidentProtection(headers)
			if d.warns != 1 || len(d.checks) != 2 || !strings.Contains(d.checks[1].What, tc.want) {
				t.Fatalf("expected custody warning %q: %+v", tc.want, d.checks)
			}
		})
	}
}
