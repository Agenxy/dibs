// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package testexec

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestScratchReclaimsOnlyOldRealTestParents(t *testing.T) {
	base := t.TempDir()
	old := time.Now().Add(-25 * time.Hour)
	for _, name := range []string{scratchPrefix + "123456", scratchPrefix + "654321", "unrelated"} {
		dir := filepath.Join(base, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if name != scratchPrefix+"654321" {
			if err := os.Chtimes(dir, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	link := filepath.Join(base, scratchPrefix+"67890")
	linkCreated := os.Symlink(filepath.Join(base, "unrelated"), link) == nil
	s, err := NewScratch(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, scratchPrefix+"123456")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old test parent survived startup: %v", err)
	}
	for _, dir := range []string{scratchPrefix + "654321", "unrelated"} {
		if _, err := os.Stat(filepath.Join(base, dir)); err != nil {
			t.Fatalf("startup touched a recent or unrelated root: %v", err)
		}
	}
	if linkCreated {
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("startup followed or removed a symlink: %v", err)
		}
	}
}

func TestInScratchRecognizesOnlyTestParents(t *testing.T) {
	handed := ScratchDir(t, ShortTempBase(), "in-")
	if filepath.Dir(filepath.Dir(handed)) == filepath.Clean(ShortTempBase()) && !InScratch(handed) {
		t.Fatalf("a fixture handed to a helper was not recognized: %s", handed)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{ShortTempBase(), home, filepath.Join(handed, "missing"), ""} {
		if InScratch(path) {
			t.Errorf("%q was taken for a test fixture", path)
		}
	}
	for name, want := range map[string]bool{
		scratchPrefix + "123": true, scratchPrefix: false, scratchPrefix + "12x": false, "123": false, ".": false,
	} {
		if got := isScratchName(name); got != want {
			t.Errorf("isScratchName(%q) = %t, want %t", name, got, want)
		}
	}
}

func TestKilledHelperLeavesNothingOutsideItsTestsParent(t *testing.T) {
	handed := ScratchDir(t, ShortTempBase(), "home-")
	parent := scratchParent(handed)
	if parent == "" {
		t.Skip("this process keeps its parent outside the short base")
	}
	outside := t.TempDir()
	for _, tc := range []struct{ home, board, want string }{
		{handed, "", parent},
		{outside, handed, parent},
		{outside, outside, ShortTempBase()},
	} {
		t.Setenv("HOME", tc.home)
		t.Setenv("DIBS_DIR", tc.board)
		if got := HelperBase(); got != tc.want {
			t.Errorf("home %q, board %q: helper works in %q, want %q", tc.home, tc.board, got, tc.want)
		}
	}
}
