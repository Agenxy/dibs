// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package testexec

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const scratchPrefix = "dibs-test-run-"

// Scratch is a private parent for one test process or runner.
type Scratch struct {
	Dir  string
	base *os.Root
	name string
}

var processScratch struct {
	sync.Mutex
	dir *Scratch
}

// ShortTempBase keeps Unix socket paths short even under macOS's default
// TMPDIR. Windows has no Unix socket path budget for these fixtures.
func ShortTempBase() string {
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		return "/tmp"
	}
	return os.TempDir()
}

// InScratch reports whether path is inside a test process's parent under the
// short base. A re-executed helper is a separate process with its own parent,
// so this recognizes the fixtures it was handed by where they are.
func InScratch(path string) bool { return scratchParent(path) != "" }

// HelperBase is where a package's process keeps its parent. A helper is often
// killed before it can clean up, so one that was handed a home or a board in
// its test's parent works inside that parent, which the test's process removes.
func HelperBase() string {
	for _, key := range []string{"HOME", "DIBS_DIR"} {
		if parent := scratchParent(os.Getenv(key)); parent != "" {
			return parent
		}
	}
	return ShortTempBase()
}

func scratchParent(path string) string {
	base, err := filepath.EvalSymlinks(ShortTempBase())
	if err != nil {
		return ""
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(base, canonical)
	if err != nil || !filepath.IsLocal(rel) {
		return ""
	}
	name, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
	if !isScratchName(name) {
		return ""
	}
	return filepath.Join(ShortTempBase(), name)
}

func isScratchName(name string) bool {
	suffix, matches := strings.CutPrefix(name, scratchPrefix)
	if !matches {
		return false
	}
	_, err := strconv.ParseUint(suffix, 10, 32)
	return err == nil
}

// NewScratch makes a parent and first reclaims same-user test parents that
// have been untouched for more than a day. It never follows a symlink.
func NewScratch(base string) (*Scratch, error) {
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	reapScratch(root, time.Now().Add(-24*time.Hour))
	dir, err := os.MkdirTemp(base, scratchPrefix)
	if err != nil {
		return nil, errors.Join(err, root.Close())
	}
	return &Scratch{Dir: dir, base: root, name: filepath.Base(dir)}, nil
}

func reapScratch(root *os.Root, cutoff time.Time) {
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "scan for old test directories in %q: %q\n", root.Name(), err)
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !isScratchName(name) || !entry.IsDir() {
			continue
		}
		path := filepath.Join(root.Name(), name)
		info, err := root.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue // another test process has already reclaimed it
		}
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "inspect old test directory %q: %q\n", path, err)
			continue
		}
		if !info.IsDir() || !info.ModTime().Before(cutoff) || !ownsScratch(path, info) {
			continue
		}
		if err := removeScratch(root, name); err != nil {
			if _, statErr := root.Lstat(name); !errors.Is(statErr, os.ErrNotExist) {
				_, _ = fmt.Fprintf(os.Stderr, "reclaim old test directory %q: %q\n", path, err)
			}
		}
	}
}

// Close removes the parent and all fixtures belonging to that run.
func (s *Scratch) Close() error {
	return errors.Join(removeScratch(s.base, s.name), s.base.Close())
}

// ProcessTemp returns the test process's shared parent, created on first use.
func ProcessTemp(base string) (string, error) {
	processScratch.Lock()
	defer processScratch.Unlock()
	if processScratch.dir == nil {
		scratch, err := NewScratch(base)
		if err != nil {
			return "", err
		}
		processScratch.dir = scratch
	}
	return processScratch.dir.Dir, nil
}

// ScratchDir creates a short child of the process's parent for one test.
func ScratchDir(t *testing.T, base, prefix string) string {
	t.Helper()
	root, err := ProcessTemp(base)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(root, prefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// #nosec G703 -- dir is the exact child allocated by MkdirTemp above.
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("clean test scratch: %v", err)
		}
	})
	return dir
}

// CloseScratch removes the test process's parent and preserves a prior failure.
func CloseScratch(code int) int {
	processScratch.Lock()
	scratch := processScratch.dir
	processScratch.dir = nil
	processScratch.Unlock()
	if scratch != nil {
		if err := scratch.Close(); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "clean test scratch: %v\n", err)
			if code == 0 {
				code = 1
			}
		}
	}
	return code
}

// Exit releases privately owned fixtures before a test helper exits.
func Exit(code int) { os.Exit(CloseScratch(code)) }
