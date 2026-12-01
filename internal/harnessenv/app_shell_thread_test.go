// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package harnessenv

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/procexec"
)

func TestAppShellThreadOwnerRejectsNestedHarnesses(t *testing.T) {
	root := t.TempDir()
	binary := filepath.Join(root, "fixture")
	if b, err := exec.Command("go", "build", "-o", binary, "./testdata/appshell").CombinedOutput(); err != nil {
		t.Fatalf("setup: build process fixture: %v: %s", err, b)
	}
	image, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal("setup:", err)
	}
	appDir := filepath.Join(root, "ChatGPT.app", "Contents", "MacOS")
	for _, dir := range []string{appDir, filepath.Join(root, "shell")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal("setup:", err)
		}
	}
	app, codex := filepath.Join(appDir, "ChatGPT"), filepath.Join(appDir, "codex")
	python := filepath.Join(root, "shell", "python3.13")
	claude := filepath.Join(root, "shell", "claude")
	bridge := filepath.Join(root, "shell", "dibs")
	for _, path := range []string{app, codex, python, claude, bridge} {
		if err := os.WriteFile(path, image, 0o700); err != nil {
			t.Fatal("setup:", err)
		}
	}
	// owner: the bridge may speak for the thread (identity).
	// native: its PID is evidence of the thread's life (liveness). A bridge a
	// shell tool started is the first and never the second: it exits with the
	// command that started it, and recording its PID marked idle agents
	// process_exited one IdleTTL after their last call.
	for _, tc := range []struct {
		name                string
		shell, nested       []string
		tool, owner, native bool
	}{
		{name: "the app-server's own bridge", owner: true, native: true},
		// A tool whose shell exec'd the bridge: same direct parent as a
		// native bridge, but in the session setsid gave the tool.
		{name: "tool command replaced by the bridge", tool: true, owner: true},
		{name: "direct Python shell", shell: []string{python, "--child"}, owner: true},
		{name: "Claude below the shell", shell: []string{python, "--child"}, nested: []string{claude, "--child"}},
		{
			name:   "bundled Codex exec below the shell",
			shell:  []string{python, "--child"},
			nested: []string{codex, "exec", "app-server", "--child"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			launch := "--child"
			if tc.tool {
				launch = "--tool-child"
			}
			args := []string{"--child", codex, "-c", "fixture=true", "app-server", launch}
			args = append(args, tc.shell...)
			args = append(args, tc.nested...)
			args = append(args, bridge, "mcp-stdio")
			checkAppShellOwner(t, app, args, tc.owner, tc.native)
		})
	}
}

func checkAppShellOwner(t *testing.T, app string, args []string, want, native bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	control, release, err := os.Pipe()
	if err != nil {
		t.Fatal("setup: pipe:", err)
	}
	defer func() { _ = control.Close(); _ = release.Close() }()
	cmd := procexec.Command(ctx, app, args...)
	cmd.Env = append(os.Environ(), "CODEX_THREAD_ID=test-shell-thread")
	cmd.Stdin = control
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal("setup: read fixture readiness:", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal("setup: start fixture:", err)
	}
	defer func() { _ = release.Close(); _ = cmd.Wait() }()
	var pid int
	var inherited bool
	if _, err := fmt.Fscan(bufio.NewReader(out), &pid, &inherited); err != nil || !inherited || pid <= 1 {
		t.Fatalf("setup: process or inherited environment missing: pid=%d inherited=%t err=%v", pid, inherited, err)
	}
	if got := AppShellThreadOwner(pid); got != want {
		t.Fatalf("owner evidence %t, want %t", got, want)
	}
	const thread = "01a00000-1111-7000-8000-000000000001"
	start := ProcessStart(pid)
	if start == "" {
		t.Fatal("setup: bridge start unavailable")
	}
	p, ok := ChatGPTBridgeProcess(pid, start, thread)
	if ok != native || ok && (!p.ChatGPTBridge || p.PID != pid || p.Session != thread || p.Start <= 0) {
		t.Errorf("bridge liveness evidence %+v/%t, want match=%t", p, ok, native)
	}
	if _, ok := ChatGPTBridgeProcess(pid, "mismatched start", thread); ok {
		t.Error("accepted a different incarnation of the bridge PID")
	}
}
