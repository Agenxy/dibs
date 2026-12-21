// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/agenxy/dibs/internal/procexec"
)

func TestCLIFixtureBuildsCompileOnceWithPrivateImagesAndExactFlags(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "main.go")
	const program = "package main\nimport \"fmt\"\nvar marker = \"plain\"\nfunc main() { fmt.Print(marker) }\n"
	if err := os.WriteFile(source, []byte(program), 0o600); err != nil {
		t.Fatal(err)
	}
	cache := newFixtureBuildCache(filepath.Join(root, "cache"), serviceFixtureSource)
	// Later test HOME/cache changes must not cause fresh Go module downloads or
	// change the compiler environment of a package-run template.
	badCache := filepath.Join(root, "not-a-cache-directory")
	if err := os.WriteFile(badCache, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOCACHE", badCache)
	const copies = 4
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	paths := make([]string, copies)
	errs := make(chan error, copies)
	var workers sync.WaitGroup
	for i := range copies {
		paths[i] = filepath.Join(t.TempDir(), "fixture"+suffix)
		workers.Go(func() { errs <- cache.copy(t, t.Context(), paths[i], source) })
	}
	workers.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(cache.entries) != 1 {
		t.Fatalf("identical concurrent requests created %d compilation entries, want one", len(cache.entries))
	}
	entry, _, err := cache.entry(source, nil)
	if err != nil {
		t.Fatal(err)
	}
	if entry.runs != 1 {
		t.Fatalf("concurrent requests compiled %d times", entry.runs)
	}
	want, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths[1:] {
		got, readErr := os.ReadFile(path)
		first, firstErr := os.Stat(paths[0])
		other, otherErr := os.Stat(path)
		if readErr != nil || firstErr != nil || otherErr != nil || !bytes.Equal(got, want) || os.SameFile(first, other) {
			t.Fatal("fixture requests did not receive identical bytes on independent inodes")
		}
	}
	if err := os.WriteFile(paths[0], []byte("mutated by a simulated upgrade"), 0o700); err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(t.TempDir(), "fresh"+suffix)
	if err := cache.copy(t, t.Context(), fresh, source, []string{}...); err != nil {
		t.Fatal(err)
	}
	if len(cache.entries) != 1 {
		t.Fatal("empty and omitted flags compiled the same program twice")
	}
	got, err := os.ReadFile(fresh)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatal("a test's writable copy changed the cached template")
	}
	run := func(path, want string) {
		t.Helper()
		out, err := procexec.Command(t.Context(), path).CombinedOutput()
		if err != nil || string(out) != want {
			t.Fatalf("fixture says %q, want %q: %v", out, want, err)
		}
	}
	run(fresh, "plain")
	stamped := filepath.Join(t.TempDir(), "stamped"+suffix)
	flags := []string{"-ldflags=-X main.marker=stamped"}
	if err := cache.copy(t, t.Context(), stamped, source, flags...); err != nil {
		t.Fatal(err)
	}
	run(stamped, "stamped")
	stampedEntry, _, err := cache.entry(source, flags)
	if err != nil || stampedEntry == entry || stampedEntry.runs != 1 {
		t.Fatal("distinct link flags reused the plain template", err)
	}
}

func TestCLIFixtureFailedBuildNeverPublishesAnImage(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "bad.go")
	if err := os.WriteFile(source, []byte("not valid Go"), 0o600); err != nil {
		t.Fatal(err)
	}
	cache := newFixtureBuildCache(filepath.Join(root, "cache"), serviceFixtureSource)
	for range 2 {
		destination := filepath.Join(t.TempDir(), "not-published")
		err := cache.copy(t, t.Context(), destination, source)
		var compileErr *fixtureCompileError
		if !errors.As(err, &compileErr) {
			t.Fatal("failed build lost its compiler error", err)
		}
		if _, err := os.Stat(destination); !os.IsNotExist(err) {
			t.Fatal("failed build published an executable", err)
		}
	}
	entry, _, err := cache.entry(source, nil)
	if err != nil || entry.runs != 1 {
		t.Fatal("failed compilation was retried or lost", err)
	}
}

func TestCLIFixtureCacheDoesNotRequireACompilerUntilBuild(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	root := t.TempDir()
	cache := newFixtureBuildCache(filepath.Join(root, "cache"), serviceFixtureSource)
	if !errors.Is(cache.toolErr, exec.ErrNotFound) || len(cache.entries) != 0 {
		t.Fatal("setup: compiler was not absent or cache eagerly built an image")
	}
	destination := filepath.Join(root, "not-published")
	err := cache.copy(t, t.Context(), destination, ".")
	if !errors.Is(err, exec.ErrNotFound) {
		t.Fatal("an actual build did not report the missing compiler", err)
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatal("a missing compiler published an executable", err)
	}
}
