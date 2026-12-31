// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFinishedCLIHelperLeavesNoTemporaryHome(t *testing.T) {
	base := t.TempDir()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCatalogDoctorProcess$")
	cmd.Env = append(os.Environ(), "TMPDIR="+base, "TEMP="+base, "TMP="+base, "DIBS_TEST_CATALOG_DOCTOR_HELPER=1")
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "READY" {
		t.Fatalf("fixture did not exit normally: %v, output %q", err, out)
	}
	homes, err := filepath.Glob(filepath.Join(base, "dibs-cli-codex-*"))
	if err != nil || len(homes) != 0 {
		t.Fatalf("finished CLI helper left temporary homes: %v (%v)", homes, err)
	}
}
