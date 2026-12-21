// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package privatelog

import (
	"os"
	"path/filepath"
	"testing"
)

func privateLogDirectory(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestOpenKeepsNormalLogAndUsesPrivateSiblingForUnsafePaths(t *testing.T) {
	for _, kind := range []string{"ordinary", "symlink", "hardlink", "directory"} {
		t.Run(kind, func(t *testing.T) {
			dir := privateLogDirectory(t)
			path := filepath.Join(dir, "dibd.log")
			outside := filepath.Join(privateLogDirectory(t), "history")
			if err := os.WriteFile(outside, []byte("untouched"), 0o600); err != nil {
				t.Fatal(err)
			}
			var err error
			switch kind {
			case "ordinary":
				err = os.WriteFile(path, []byte("history"), 0o644)
			case "symlink":
				err = os.Symlink(outside, path)
			case "hardlink":
				err = os.Link(outside, path)
			case "directory":
				err = os.Mkdir(path, 0o700)
			}
			if err != nil {
				t.Fatal(err)
			}
			f, warning := Open(dir, "dibd.log")
			if f == nil {
				t.Fatal("no nonfatal log sink", warning)
			}
			defer func() { _ = f.Close() }()
			if (warning == nil) != (kind == "ordinary") {
				t.Fatal("normal/fallback decision", warning)
			}
			info, err := f.Stat()
			if err != nil || info.Mode().Perm() != 0o600 {
				t.Fatal("log not private")
			}
			if _, err := f.WriteString("continued"); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(outside)
			if err != nil || string(before) != "untouched" {
				t.Fatal("unsafe target changed")
			}
			if Inherited(dir, "not-the-process-stderr.log") {
				t.Fatal("unrelated stderr read as service log")
			}
		})
	}
}

func TestNoSafeDirectoryOrInvalidBasenameDiscardsWithoutStopping(t *testing.T) {
	dir := privateLogDirectory(t)
	for _, tc := range []struct{ dir, name string }{{filepath.Join(dir, "missing"), "dibd.log"}, {dir, "nested/dibd.log"}} {
		f, warning := Open(tc.dir, tc.name)
		if f == nil || warning == nil || f.Name() != os.DevNull {
			t.Fatal("unavailable log must discard with diagnostic", warning)
		}
		if _, err := f.WriteString("still running"); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
	}
}
