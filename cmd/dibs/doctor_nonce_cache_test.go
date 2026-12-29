// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDoctorReportsScopedRecoveryCachePressure(t *testing.T) {
	dir := cliIPCProfile(t)
	t.Setenv("DIBS_DIR", dir)
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	path := filepath.Join(dir, scopedNonceStore)
	const fixture = `{"scope:v1:first-sweep":"1700000000","synthetic-agent":"synthetic-secret"}`
	if err := os.WriteFile(path, []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}
	const warnAt = 40_000_000 // explicit early-retirement diagnostic threshold, decimal MB.
	for _, tc := range []struct {
		name string
		size int64
		warn bool
	}{{"below", warnAt - 1, false}, {"at", warnAt, false}, {"above", warnAt + 1, true}} {
		t.Run(tc.name, func(t *testing.T) {
			// Set the logical size without serializing a production-sized cache.
			if err := os.Truncate(path, tc.size); err != nil {
				t.Fatal(err)
			}
			out, _ := captureStdout(t, func() error { return doctor([]string{"--json"}) })
			var report doctorReport
			if err := json.Unmarshal([]byte(out), &report); err != nil {
				t.Fatalf("invalid doctor report: %v", err)
			}
			found := false
			for _, check := range report.Checks {
				if !strings.Contains(check.What, "recovery cache") {
					continue
				}
				found = true
				if check.Level != "warning" || !strings.Contains(check.What, "160 MiB") ||
					!strings.Contains(check.Fix, "refuses") || !strings.Contains(check.Fix, "12 Feb 2024") {
					t.Errorf("missing limit, refusal or eligibility date: %+v", check)
				}
			}
			if found != tc.warn {
				t.Errorf("recovery cache warning present = %v, want %v", found, tc.warn)
			}
			if strings.Contains(out, "synthetic-agent") || strings.Contains(out, "synthetic-secret") {
				t.Error("doctor printed a recovery cache key or value")
			}
		})
	}
}
