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

func TestDoctorPrivateAuditPassesBeyondOldEntryLimit(t *testing.T) {
	dir := usedDoctorProfile(t)
	for i := range 4200 {
		usedDoctorFile(t, filepath.Join(dir, fmt.Sprintf("part-%05d", i)), 0o600)
	}
	report, out, err := usedDoctorReport(t)
	if err != nil || !report.Healthy || strings.Contains(out, "INCOMPLETE") {
		t.Fatalf("complete private tree still truncated at the old entry limit: err=%v report=%s", err, out)
	}
}

func TestDoctorPrivateAuditFindsExposureBeyondOldEntryLimit(t *testing.T) {
	dir := usedDoctorProfile(t)
	for i := range 4200 {
		usedDoctorFile(t, filepath.Join(dir, fmt.Sprintf("part-%05d", i)), 0o600)
	}
	bad := filepath.Join(dir, "zz-private-key")
	usedDoctorFile(t, bad, 0o644)
	report, out, err := usedDoctorReport(t)
	if err == nil || report.Healthy || !strings.Contains(out, bad) {
		t.Fatalf("private exposure after the old entry limit disappeared: err=%v report=%s", err, out)
	}
	info, statErr := os.Lstat(bad)
	if statErr != nil || info.Mode().Perm() != 0o644 {
		t.Fatal("audit changed private data", statErr)
	}
	if strings.Contains(out, "synthetic fixture only") {
		t.Fatal("audit printed file contents")
	}
}
