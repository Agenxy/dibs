// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/procexec"
)

// Linux's real Taskfile install writes a private, unloaded user unit. Archive
// that generated fixture artifact before testing a manually managed daemon;
// no system service is loaded, changed or asked to start. macOS uses the same
// runtime proof without entering the native app installer at all.
func (f *admittedWriterFixture) taskInstall(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Fatal("real Taskfile proof is Linux-only; never install a production-id Mac app")
	}
	if f.sourceClone == "" {
		f.sourceClone = filepath.Join(f.home, "source")
		clone := procexec.Command(t.Context(), "git", "clone", "--quiet", "--no-local", "../..", f.sourceClone)
		clone.Env = cliFixtureBuilds.env
		if out, err := clone.CombinedOutput(); err != nil {
			t.Fatalf("source fixture clone: %v %s", err, out)
		}
		for _, args := range [][]string{{"trust"}, {"install"}} {
			mise := procexec.Command(t.Context(), "mise", args...)
			mise.Dir, mise.Env = f.sourceClone, cliFixtureBuilds.env
			if out, err := mise.CombinedOutput(); err != nil {
				t.Fatalf("source fixture runner: %v %s", err, out)
			}
		}
		f.sourceOverlay = f.overlay(t, f.sourceClone, admittedFeatureB)
	}
	env := append(os.Environ(), "GOFLAGS="+strconv.Quote("-overlay="+f.sourceOverlay))
	// Retain normal compiler caches while keeping every runtime HOME/profile
	// private. This is the same dependency cache used by the outer CI process.
	for _, key := range []string{"GOCACHE", "GOMODCACHE"} {
		goEnv := procexec.Command(t.Context(), cliFixtureBuilds.tool, "env", key)
		goEnv.Dir, goEnv.Env = cliFixtureBuilds.source, cliFixtureBuilds.env
		out, err := goEnv.Output()
		if err != nil {
			t.Fatal("source fixture compiler cache:", err)
		}
		env = append(env, key+"="+strings.TrimSpace(string(out)))
	}
	install := procexec.Command(t.Context(), "task", "install", "DEST="+f.bin)
	install.Dir, install.Env = f.sourceClone, env
	if out, err := install.CombinedOutput(); err != nil {
		t.Fatalf("real private task install: %v\n%s", err, out)
	}
	if observed := runningDaemon(f.board); observed.pid != 0 || observed.unknown {
		t.Fatalf("source install unexpectedly started a fixture writer: %+v", observed)
	}
	unit := filepath.Join(f.home, "config", "systemd", "user", "dibs.service")
	body, err := os.ReadFile(unit)
	if err != nil || !strings.Contains(string(body), f.bin) || !strings.Contains(string(body), f.board) {
		t.Fatalf("source install did not produce the private generated user unit: %v", err)
	}
	f.sourceInstalls++
	archived := filepath.Join(f.home, fmt.Sprintf("unloaded-source-unit-%d.service", f.sourceInstalls))
	if err := os.Rename(unit, archived); err != nil {
		t.Fatal("archive unloaded fixture unit:", err)
	}
	version, err := readArtifactVersion(filepath.Join(f.bin, "dibd"))
	if err != nil || !releasedBuild(version) || strings.HasPrefix(version, "devel") {
		t.Fatalf("real source install lost its computed build stamp: %q %v", version, err)
	}
	if !matchesUpgradePayload(f.bin, version, false) {
		t.Fatal("real source install did not produce a matching CLI/daemon pair")
	}
	t.Logf("real source task install %d completed with computed build %s", f.sourceInstalls, version)
	return version
}
