// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/testexec"
)

// Keep every package test away from the person's real desktop lock while
// retaining the production lock resolution, acquisition and fallback decisions.
func TestMain(m *testing.M) {
	// A re-executed helper is often killed before it can clean up, so it works
	// inside the home its test gave it, which that test's process removes.
	var cache string
	var err error
	if home := os.Getenv("HOME"); testexec.InScratch(home) {
		cache, err = os.MkdirTemp(home, "helper-")
	} else {
		cache, err = testexec.ProcessTemp(testexec.ShortTempBase())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	backgroundPairCacheDir = func() (string, error) { return cache, nil }
	// The person's app is not part of any test. Fixtures that open assume it
	// is running; TestRealShowerNeverLaunchesAQuitChatGPT covers the refusal.
	chatGPTMainRunning = func() bool { return true }
	// Child `go build` fixtures must keep the caller's module and build
	// caches once HOME moves, or they download every dependency again and a
	// slow proxy fails the gate (#859). Resolve them before HOME changes.
	pinGoCaches()
	// Claude session/settings and the default Codex home are also profile
	// reads. Individual fixtures may replace these with another private home.
	for key, value := range map[string]string{
		"HOME": cache, "USERPROFILE": cache, "XDG_CACHE_HOME": filepath.Join(cache, "cache"), "LOCALAPPDATA": filepath.Join(cache, "cache"),
	} {
		if err := os.Setenv(key, value); err != nil {
			panic(err)
		}
	}
	testexec.Exit(m.Run())
}

// pinGoCaches exports the caller's resolved Go caches unless already set.
func pinGoCaches() {
	out, err := exec.Command("go", "env", "GOMODCACHE", "GOCACHE").Output()
	if err != nil {
		return
	}
	vals := strings.Split(strings.TrimSpace(string(out)), "\n")
	for i, key := range []string{"GOMODCACHE", "GOCACHE"} {
		if i < len(vals) && vals[i] != "" && os.Getenv(key) == "" {
			if err := os.Setenv(key, strings.TrimSpace(vals[i])); err != nil {
				panic(err)
			}
		}
	}
}
