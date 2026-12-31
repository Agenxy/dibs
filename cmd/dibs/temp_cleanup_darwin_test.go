// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFinishedCLIHelperKeepsStaleCleanupWarningOffItsProtocol(t *testing.T) {
	base := t.TempDir()
	stale := filepath.Join(base, "dibs-test-run-12345")
	if err := os.Mkdir(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/bin/chmod", "+a", "everyone deny delete", stale).CombinedOutput(); err != nil {
		t.Fatalf("install stale parent ACL: %v: %s", err, out)
	}
	t.Cleanup(func() {
		if out, err := exec.Command("/bin/chmod", "-a", "everyone deny delete", stale).CombinedOutput(); err != nil {
			t.Errorf("restore stale parent ACL: %v: %s", err, out)
		}
	})
	old := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}

	diagnostic := strings.TrimSpace(checkFinishedCLIHelperScratch(t, base))
	if !strings.HasPrefix(diagnostic, "reclaim old test directory ") ||
		!strings.Contains(diagnostic, stale) || strings.Contains(diagnostic, "\n") {
		t.Fatalf("want one stale parent diagnostic, got %q", diagnostic)
	}
}
