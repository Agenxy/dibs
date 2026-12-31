// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package testexec

import (
	"os"
	"path/filepath"
)

// HarnessHomeEnv redirects Claude records and peer sockets, Codex rollouts and
// IPC, and the desktop wake lock. Tests can add records inside these roots.
func HarnessHomeEnv(home string) map[string]string {
	cache := filepath.Join(home, ".cache")
	return map[string]string{
		"HOME":               home,
		"USERPROFILE":        home,
		"CODEX_HOME":         filepath.Join(home, ".codex"),
		"CLAUDE_CONFIG_DIR":  filepath.Join(home, ".claude"),
		"CLAUDE_CODE_TMPDIR": home,
		"XDG_RUNTIME_DIR":    home,
		"XDG_CACHE_HOME":     cache,
		"LOCALAPPDATA":       cache,
	}
}

// SetHarnessHome sets the private profile paths at package startup.
func SetHarnessHome(home string) {
	for key, value := range HarnessHomeEnv(home) {
		if err := os.Setenv(key, value); err != nil {
			panic(err)
		}
	}
}

// WithHarnessHome gives a package's engines private profiles before they
// start. Use at TestMain, so it also covers tests that run in parallel.
func WithHarnessHome(run func() int) (code int) {
	// Preserve the caller's Go cache defaults for child builds after HOME
	// moves. CLI fixtures that resolve go env themselves keep their setup.
	home, homeErr := os.UserHomeDir()
	cache, cacheErr := os.UserCacheDir()
	if homeErr == nil {
		setDefaultEnv("GOPATH", filepath.Join(home, "go"))
	}
	if cacheErr == nil {
		setDefaultEnv("GOCACHE", filepath.Join(cache, "go-build"))
	}

	parent, err := ProcessTemp(ShortTempBase())
	if err != nil {
		panic(err)
	}
	defer func() { code = CloseScratch(code) }()
	root, err := os.MkdirTemp(parent, "h-")
	if err != nil {
		panic(err)
	}
	SetHarnessHome(root)
	return run()
}

func setDefaultEnv(key, value string) {
	if os.Getenv(key) == "" {
		if err := os.Setenv(key, value); err != nil {
			panic(err)
		}
	}
}
