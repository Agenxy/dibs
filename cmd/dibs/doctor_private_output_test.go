// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func privateDoctorOutputProfiles(t *testing.T) (string, string) {
	t.Helper()
	dir := usedDoctorProfile(t)
	var last string
	for i := range 4 {
		last = filepath.Join(filepath.Dir(dir), fmt.Sprintf(".dibs-keep-%02d", i))
		if err := os.Mkdir(last, 0o700); err != nil {
			t.Fatal(err)
		}
		usedDoctorFile(t, filepath.Join(last, "private-state"), 0o600)
		if err := os.Mkdir(filepath.Join(last, "rollback-program"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir, last
}

func TestDoctorPrivateAuditDefaultTextSummarizesCompleteScopes(t *testing.T) {
	_, _ = privateDoctorOutputProfiles(t)
	out, err := captureStdout(t, func() error { return doctor([]string{"--ipc-preflight"}) })
	if err != nil || strings.Count(out, "private audit summary:") != 1 ||
		!strings.Contains(out, "5 scope folders fully checked; 13 metadata checks; 4 retained program copies") ||
		strings.Contains(out, "private audit scope ") || strings.Contains(out, "absent at check") ||
		strings.Contains(out, "private audit sibling-profile inventory: complete") ||
		strings.Contains(out, "retained program copies:") {
		t.Fatalf("complete scope text was not condensed into one truthful summary: err=%v output=%s", err, out)
	}
}

func TestDoctorPrivateAuditJSONAndVerboseKeepScopeDetail(t *testing.T) {
	dir, other := privateDoctorOutputProfiles(t)
	report, out, err := usedDoctorReport(t)
	if err != nil || !report.Healthy || !strings.Contains(out, "private audit scope "+other) ||
		!strings.Contains(out, "absent at check") {
		t.Fatalf("JSON lost full scope detail: %v %s", err, out)
	}
	for _, flag := range []string{"--verbose", "-v"} {
		out, err := captureStdout(t, func() error { return doctor([]string{"--ipc-preflight", flag}) })
		if err != nil || !strings.Contains(out, "private audit scope "+dir) ||
			!strings.Contains(out, "private audit scope "+other) || !strings.Contains(out, "absent at check") {
			t.Fatalf("existing %s did not retain scope detail: %v %s", flag, err, out)
		}
	}
}

func TestDoctorPrivateAuditDefaultTextNamesPartialScopeAndKeepsFindings(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can enumerate mode-000 directories")
	}
	dir, other := privateDoctorOutputProfiles(t)
	blocked := filepath.Join(dir, "unreadable-private-folder")
	if err := os.Mkdir(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	usedDoctorFile(t, filepath.Join(blocked, "private-state"), 0o600)
	if err := os.Chmod(blocked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(blocked, 0o700); err != nil {
			t.Error(err)
		}
	})
	out, err := captureStdout(t, func() error { return doctor([]string{"--ipc-preflight"}) })
	if err == nil || !strings.Contains(out, "private audit scope "+dir+": PARTIAL") ||
		!strings.Contains(out, blocked) || !strings.Contains(out, "private Dibs data audit INCOMPLETE") ||
		strings.Contains(out, "private audit scope "+other) {
		t.Fatalf("partial scope was hidden or complete detail still buried it: err=%v output=%s", err, out)
	}
	report, jsonOut, jsonErr := usedDoctorReport(t)
	if jsonErr == nil || report.Healthy || !report.Incomplete || !strings.Contains(jsonOut, "private audit scope "+other) {
		t.Fatalf("partial JSON lost coverage or its failure status: %v %s", jsonErr, jsonOut)
	}
	for _, check := range report.Checks {
		if check.Level == "problem" && !strings.Contains(out, check.What) {
			t.Fatalf("text lost a problem retained in JSON: %s", check.What)
		}
	}
}
