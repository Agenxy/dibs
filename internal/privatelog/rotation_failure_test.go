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

func TestUnsafeArchiveKeepsServingAndWarnsOnceWithoutTouchingIt(t *testing.T) {
	if os.Getenv("DIBS_ROTATION_FAILURE_CHILD") == "1" {
		rotationThreshold = "128"
		Configure(os.Getenv("DIBS_LOG_ROTATION_DIR"), "dibd.log")
		for range 8 {
			if _, err := Writer().Write([]byte("still-serving\n")); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	for _, kind := range []string{"symlink", "hardlink", "directory", "public"} {
		t.Run(kind, func(t *testing.T) {
			dir := privateLogDirectory(t)
			outside := filepath.Join(privateLogDirectory(t), "untouched")
			if err := os.WriteFile(outside, []byte("foreign-content"), 0o600); err != nil {
				t.Fatal(err)
			}
			archive := filepath.Join(dir, "dibd.log.1")
			var err error
			switch kind {
			case "symlink":
				err = os.Symlink(outside, archive)
			case "hardlink":
				err = os.Link(outside, archive)
			case "directory":
				err = os.Mkdir(archive, 0o700)
			case "public":
				err = os.WriteFile(archive, []byte("private-before"), 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(archive)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "dibd.log")
			if err := os.WriteFile(path, []byte(strings.Repeat("x", 256)), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := procexec.Command(t.Context(), os.Args[0], "-test.run=^TestUnsafeArchiveKeepsServingAndWarnsOnceWithoutTouchingIt$")
			cmd.Env = append(os.Environ(), "DIBS_ROTATION_FAILURE_CHILD=1", "DIBS_LOG_ROTATION_DIR="+dir)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("rotation failure stopped serving: %v: %s", err, out)
			}
			b, err := os.ReadFile(path)
			if err != nil || strings.Count(string(b), "still-serving") != 8 ||
				strings.Count(string(b), "private service log rotation failed") != 1 {
				t.Fatalf("old sink must keep output and exactly one warning: %v: %q", err, b)
			}
			after, err := os.Lstat(archive)
			if err != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() {
				t.Fatal("refused archive changed", err)
			}
			b, err = os.ReadFile(outside)
			if err != nil || string(b) != "foreign-content" {
				t.Fatal("external target changed", err)
			}
			if _, err := os.Lstat(path + ".2"); !os.IsNotExist(err) {
				t.Fatal("refusal partially shifted history", err)
			}
		})
	}
}
