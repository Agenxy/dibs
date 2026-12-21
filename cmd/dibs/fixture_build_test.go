// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/procexec"
)

// TestMain owns compiled templates until ALL tests and their children finish.
// Only compilation is shared: every caller gets its own inode, so an upgrade,
// rename, signature mutation or cleanup cannot modify another test's image.
// Capture the build environment before tests start changing HOME/PATH. Runtime
// commands still receive each test's own environment and preparation probe.
var cliFixtureBuilds *fixtureBuildCache

type fixtureBuildCache struct {
	root, source, tool string
	toolErr            error
	env                []string
	mu                 sync.Mutex
	entries            map[string]*fixtureBuildEntry
}

type fixtureBuildEntry struct {
	once    sync.Once
	path    string
	elapsed time.Duration
	err     error
	runs    int
}

// Preserve the two old optional stand-in compiler skips without turning a
// private-copy failure into a skip as a side effect of sharing compilation.
type fixtureCompileError struct{ error }

func (e *fixtureCompileError) Unwrap() error { return e.error }

func newFixtureBuildCache(root, source string) *fixtureBuildCache {
	tool, err := exec.LookPath("go")
	// Some re-exec fixtures intentionally have no compiler on PATH. Creating
	// their cache must not require compilation; preserve any lookup failure
	// until a caller actually requests a build.
	return &fixtureBuildCache{
		root: root, source: source, tool: tool, toolErr: err, env: os.Environ(),
		entries: make(map[string]*fixtureBuildEntry),
	}
}

func buildCLIFixture(t *testing.T, destination, source string, flags ...string) {
	t.Helper()
	if err := cliFixtureBuilds.copy(t, t.Context(), destination, source, flags...); err != nil {
		t.Fatal(err)
	}
}

func (c *fixtureBuildCache) entry(source string, flags []string) (*fixtureBuildEntry, string, error) {
	if !filepath.IsAbs(source) {
		source = filepath.Join(c.source, source)
	}
	source, err := filepath.EvalSymlinks(source)
	if err != nil {
		return nil, "", err
	}
	// Exact flags (including tags, trimpath and version stamps) are identity,
	// not optional tuning. A stamped CLI must never borrow the plain image.
	key, err := json.Marshal(struct {
		Source string
		Flags  []string
	}{source, append([]string(nil), flags...)})
	if err != nil {
		return nil, "", err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(key))
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[digest]
	if entry == nil {
		entry = &fixtureBuildEntry{path: filepath.Join(c.root, digest, "image")}
		c.entries[digest] = entry
	}
	return entry, source, nil
}

func (c *fixtureBuildCache) copy(t *testing.T, ctx context.Context, destination, source string, flags ...string) error {
	t.Helper()
	entry, canonical, err := c.entry(source, flags)
	if err != nil {
		return err
	}
	built := false
	entry.once.Do(func() {
		built = true
		entry.runs++
		start := time.Now()
		defer func() { entry.elapsed = time.Since(start) }()
		entry.err = c.compile(ctx, entry.path, canonical, flags)
	})
	t.Logf("fixture build source=%s flags=%q compiled=%t build_elapsed=%s", source, flags, built, entry.elapsed)
	if entry.err != nil {
		return entry.err
	}
	return copyFixtureImage(entry.path, destination)
}

func (c *fixtureBuildCache) compile(ctx context.Context, image, source string, flags []string) error {
	if c.toolErr != nil {
		return &fixtureCompileError{c.toolErr}
	}
	if err := os.MkdirAll(filepath.Dir(image), 0o700); err != nil {
		return err
	}
	args := append([]string{"build"}, flags...)
	args = append(args, "-o", image, source)
	cmd := procexec.Command(ctx, c.tool, args...)
	cmd.Dir, cmd.Env = c.source, c.env
	if out, err := cmd.CombinedOutput(); err != nil {
		return &fixtureCompileError{fmt.Errorf("build fixture %s %q: %w: %s", source, flags, err, out)}
	}
	return os.Chmod(image, 0o500)
}

func copyFixtureImage(source, destination string) (err error) {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		return err
	}
	defer func() {
		closeErr := out.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(destination)
		}
	}()
	_, err = io.Copy(out, in)
	return err
}
