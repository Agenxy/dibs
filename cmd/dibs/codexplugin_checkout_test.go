// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// The real app-server can refresh a machine-wide cache from a project
// catalog. A fake installer cannot prove that opening this checkout leaves
// the installed plugin and its approved hooks alone.
func TestCodexCheckoutPreservesInstalledPlugin(t *testing.T) {
	name := os.Getenv("DIBS_CODEX_TEST_BIN")
	if name == "" {
		t.Skip("run task test:codex-marketplace to test against real Codex")
	}
	bin, err := exec.LookPath(name)
	if err != nil {
		t.Fatal(err)
	}
	bin, err = filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	checkout, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	checkout, err = filepath.EvalSymlinks(checkout)
	if err != nil {
		t.Fatal(err)
	}

	home, profile, outside := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CODEX_HOME", profile)
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("CODEX_API_KEY", "")
	t.Chdir(outside)
	config := filepath.Join(profile, "config.toml")
	if err := os.WriteFile(config, []byte(fmt.Sprintf("[projects.%q]\ntrust_level = \"trusted\"\n", checkout)), 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err := planCodexPlugin(bin)
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.install(os.Stdout, os.Stderr); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	app, err := startAppServer(ctx, bin)
	if err != nil {
		t.Fatal(err)
	}
	defer app.close()
	hooks, err := app.dibsHooksAt(outside)
	if err != nil || len(hooks) != 3 {
		t.Fatalf("expected three installed Dibs hooks before refresh: %v, %v", hooks, err)
	}
	if err := app.trust(hooks); err != nil {
		t.Fatal(err)
	}

	for _, cwd := range []string{outside, checkout, filepath.Join(checkout, "plugins", "codex")} {
		if err := app.call("plugin/list", map[string]any{
			"cwds": []string{cwd}, "forceRefetch": true, "marketplaceKinds": []string{"local"},
		}, nil); err != nil {
			t.Fatal(err)
		}
		if got := plan.currentVersion(); got != plan.version {
			t.Fatalf("catalog refresh for %s replaced cached Dibs %q (verified current version %q)", cwd, plan.version, got)
		}
		got, err := app.dibsHooksAt(cwd)
		if err != nil || len(got) != len(hooks) {
			t.Fatalf("catalog refresh for %s changed the Dibs hook count: %v, %v", cwd, got, err)
		}
		want := make(map[string]string, len(hooks))
		for _, h := range hooks {
			want[h.Key] = h.CurrentHash
		}
		for _, h := range got {
			if h.PluginID != "dibs@dibs" || want[h.Key] != h.CurrentHash || h.CurrentHash == "" || !h.live() {
				t.Fatalf("catalog refresh for %s changed an installed, approved Dibs hook: %+v", cwd, h)
			}
			delete(want, h.Key)
		}
	}
}
