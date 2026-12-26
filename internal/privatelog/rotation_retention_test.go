// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package privatelog

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/agenxy/dibs/internal/procexec"
)

func TestOversizedStartupLogAgesOutWithoutDeletingLookalikes(t *testing.T) {
	dir := privateLogDirectory(t)
	f, err := os.OpenFile(filepath.Join(dir, "dibd.log"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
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
	lookalikes := []string{"dibd.log.4", "dibd.log.1.keep", "other.log"}
	for _, name := range lookalikes {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("operator-kept"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := procexec.Command(t.Context(), os.Args[0], "-test.run=^TestRotationRebindsRawStreamsAndIndependentCrashSink$")
	cmd.Env = append(os.Environ(), "DIBS_ROTATION_RUNTIME_CHILD=streams", "DIBS_LOG_ROTATION_DIR="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("rotation child: %v: %s", err, out)
	}
	for _, name := range ServiceLogNames() {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || info.Size() >= oversized || info.Mode().Perm() != 0o600 {
			t.Fatal("oversized old file failed to age out of private retention", name, info, err)
		}
	}
	for _, name := range lookalikes {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(b) != "operator-kept" {
			t.Fatal("rotation touched an operator lookalike", name, err)
		}
	}
}
