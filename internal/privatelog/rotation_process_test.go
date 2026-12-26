// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package privatelog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/procexec"
)

func TestConfigureRotatesOversizedLogBeforeAppending(t *testing.T) {
	if os.Getenv("DIBS_LOG_ROTATION_CHILD") == "startup" {
		Configure(os.Getenv("DIBS_LOG_ROTATION_DIR"), "dibd.log")
		if _, err := os.Stdout.WriteString("new-process-output\n"); err != nil {
			t.Fatal(err)
		}
		return
	}
	dir := privateLogDirectory(t)
	path := filepath.Join(dir, "dibd.log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	const oversized = 21 << 20
	if err := f.Truncate(oversized); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := procexec.Command(t.Context(), os.Args[0], "-test.run=^TestConfigureRotatesOversizedLogBeforeAppending$")
	cmd.Env = append(os.Environ(), "DIBS_LOG_ROTATION_CHILD=startup", "DIBS_LOG_ROTATION_DIR="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child failed: %v: %s", err, out)
	}
	old, err := os.Lstat(path + ".1")
	if err != nil || old.Size() != oversized || old.Mode().Perm() != 0o600 {
		t.Fatalf("oversized existing log was not privately archived before append: %v / %v", old, err)
	}
	current, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(current), "new-process-output") || len(current) > 4096 {
		t.Fatalf("new output did not reach a fresh current log: bytes=%d error=%v", len(current), err)
	}
}
