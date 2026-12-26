// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package privatelog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/procexec"
)

func TestRotationRefusesAnArchiveReadACLWithoutRepairingIt(t *testing.T) {
	dir := privateLogDirectory(t)
	archive := filepath.Join(dir, "dibd.log.1")
	if err := os.WriteFile(archive, []byte("archive-kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := procexec.Command(t.Context(), "/bin/chmod", "+a", "everyone allow read", archive).CombinedOutput(); err != nil {
		t.Fatalf("setup ACL: %v: %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "dibd.log"), []byte(strings.Repeat("x", 256)), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := procexec.Command(t.Context(), os.Args[0], "-test.run=^TestUnsafeArchiveKeepsServingAndWarnsOnceWithoutTouchingIt$")
	cmd.Env = append(os.Environ(), "DIBS_ROTATION_FAILURE_CHILD=1", "DIBS_LOG_ROTATION_DIR="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("archive ACL stopped serving: %v: %s", err, out)
	}
	current, err := os.ReadFile(filepath.Join(dir, "dibd.log"))
	if err != nil || strings.Count(string(current), "still-serving") != 8 ||
		strings.Count(string(current), "private service log rotation failed") != 1 {
		t.Fatal("ACL refusal lost current output/warn-once", err, string(current))
	}
	listing, err := procexec.Command(t.Context(), "/bin/ls", "-le", archive).CombinedOutput()
	if err != nil || !strings.Contains(string(listing), "everyone allow read") {
		t.Fatal("rotation stripped the refused ACL", err, string(listing))
	}
	b, err := os.ReadFile(archive)
	if err != nil || string(b) != "archive-kept" {
		t.Fatal("rotation changed the refused archive", err)
	}
}
