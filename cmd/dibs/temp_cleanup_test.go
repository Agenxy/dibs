// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFinishedCLIHelperLeavesNoTemporaryHome(t *testing.T) {
	checkFinishedCLIHelperScratch(t, t.TempDir())
}

func checkFinishedCLIHelperScratch(t *testing.T, base string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCatalogDoctorProcess$")
	cmd.Env = append(os.Environ(), "TMPDIR="+base, "TEMP="+base, "TMP="+base,
		"DIBS_TEST_CATALOG_DOCTOR_HELPER=1", "DIBS_TEST_CATALOG_REPORT_SCRATCH=1")
	out, err := cmd.CombinedOutput()
	ready, dir, ok := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if err != nil || ready != "READY" || !ok || filepath.Dir(dir) != base {
		t.Fatalf("fixture did not exit normally: %v, output %q", err, out)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("finished CLI helper left temporary home %s: %v", dir, err)
	}
	return string(out)
}
