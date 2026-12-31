// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/procexec"
)

func TestFinishedCLIHelperLeavesNoTemporaryHome(t *testing.T) {
	checkFinishedCLIHelperScratch(t, t.TempDir())
}

func checkFinishedCLIHelperScratch(t *testing.T, base string) string {
	t.Helper()
	cmd := procexec.Command(t.Context(), os.Args[0], "-test.run=^TestCatalogDoctorProcess$")
	cmd.Env = append(os.Environ(), cliScratchBaseEnv+"="+base,
		"DIBS_TEST_CATALOG_DOCTOR_HELPER=1", "DIBS_TEST_CATALOG_REPORT_SCRATCH=1")
	var diagnostic bytes.Buffer
	cmd.Stderr = &diagnostic
	out, err := cmd.Output()
	ready, dir, ok := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if err != nil || ready != "READY" || !ok || filepath.Dir(dir) != base {
		t.Fatalf("fixture did not exit normally: %v, stdout %q, stderr %q", err, out, diagnostic.String())
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("finished CLI helper left temporary home %s: %v", dir, err)
	}
	return diagnostic.String()
}
