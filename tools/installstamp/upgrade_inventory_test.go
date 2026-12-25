// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/testexec"
)

func TestTaskInstallRefusesUnknownFilesBeforeReplacingBinaries(t *testing.T) {
	if runtime.GOOS == "windows" || testing.Short() {
		t.Skip("real Unix source install in a private clone")
	}
	ctx, cancel := testexec.BuildContext(t, 4*time.Minute)
	defer cancel()
	private, err := os.MkdirTemp("", "dibs-932-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(private) })
	scratch, err := filepath.EvalSymlinks(private)
	if err != nil {
		t.Fatal(err)
	}
	clone, dest := filepath.Join(scratch, "repo"), filepath.Join(scratch, "installed")
	installCommand(t, ctx, "../..", nil, "git", "clone", "--quiet", "--no-local", ".", clone)
	installCommand(t, ctx, clone, nil, "mise", "trust")
	installCommand(t, ctx, clone, nil, "mise", "install")
	flags := isolatedServiceInstall(t, clone, scratch, dest)
	dir := filepath.Join(scratch, "board")
	for _, path := range []string{dir, dest} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "ledger.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"stray-first.json", "stray-last.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const retained = "previous installed image must not be replaced"
	for _, name := range []string{"dibs", "dibd"} {
		if err := os.WriteFile(filepath.Join(dest, name), []byte(retained), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env := append(isolatedInstallEnv(scratch, flags), "CODEX_HOME="+filepath.Join(scratch, "codex"))
	cmd := privateInstallTask(ctx, clone, env, dest)
	out, runErr := cmd.CombinedOutput()
	if ctx.Err() != nil || runErr == nil || !strings.Contains(string(out), "stray-first.json") ||
		!strings.Contains(string(out), "stray-last.json") {
		t.Errorf("install did not report all unknown state at its pre-replacement door: %v\n%s", runErr, out)
	}
	for _, name := range []string{"dibs", "dibd"} {
		body, err := os.ReadFile(filepath.Join(dest, name))
		if err != nil || string(body) != retained {
			t.Errorf("install replaced %s before refusing unknown state: %v", name, err)
		}
	}
}
