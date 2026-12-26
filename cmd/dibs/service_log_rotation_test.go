// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/procexec"
)

// Enter at the production opt-in and actual MCP handlers, not Configure or a
// hand-installed writer. Disabling only main's Writer hook must fail this test.
func TestRealDaemonRotatesServiceLogsWhileServingAndCapturesCrash(t *testing.T) {
	root := cliIPCProfile(t)
	dir := filepath.Join(root, "board")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, "dibd")
	buildCLIFixture(t, binary, "../dibd", "-ldflags=-X github.com/agenxy/dibs/internal/privatelog.rotationThreshold=256")
	f := startSystemTestDaemonWithEnv(t, binary, dir, root,
		[]string{"DIBS_SERVICE_LOG=1", "DIBS_LOG_RPC=1", "GOTRACEBACK=single"})
	for i := range 12 {
		f.register(t, fmt.Sprintf("rotation-agent-%d", i))
	}
	if !bytes.Contains(f.board(t), []byte("rotation-agent-11")) {
		t.Fatal("daemon did not keep serving actual MCP writes across rotations")
	}
	assertRefusedStartupLeavesRotationOwner(t, f, binary, dir)
	names := []string{"dibd.log", "dibd.log.1", "dibd.log.2", "dibd.log.3"}
	var sawRPC bool
	for _, name := range names {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("real daemon missing private current/archive %s: %v", name, err)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		sawRPC = sawRPC || bytes.Contains(b, []byte("mcp rpc"))
		largest := 0
		for line := range bytes.SplitSeq(b, []byte("\n")) {
			if len(line)+1 > largest {
				largest = len(line) + 1
			}
		}
		// Only the settled current file has this bound. Archived raw bursts
		// can overshoot before the owner's next check, by the agreed policy.
		if name == "dibd.log" && len(b) > 256+largest {
			t.Fatalf("settled log exceeds threshold plus largest managed write: %s bytes=%d largest=%d", name, len(b), largest)
		}
	}
	if !sawRPC {
		t.Fatal("fixture did not exercise actual managed MCP log writes")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if bytes.HasPrefix([]byte(entry.Name()), []byte("dibd.log.")) && entry.Name() != names[1] &&
			entry.Name() != names[2] && entry.Name() != names[3] && entry.Name() != "dibd.log.lock" {
			t.Fatal("retained more than three older files", entry.Name())
		}
	}
	check := procexec.Command(t.Context(), binary, "-dir", dir, "-check")
	check.Env = f.cmd.Env
	if out, err := check.CombinedOutput(); err != nil {
		t.Fatalf("production preflight rejected its own rotated logs/lock: %v %s", err, out)
	}
	if err := f.cmd.Process.Signal(syscall.SIGQUIT); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-f.done:
		f.stopped = true
		if err == nil {
			t.Fatal("crash control exited successfully")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("disposable crash did not finish")
	}
	current, err := os.ReadFile(filepath.Join(dir, names[0]))
	if err != nil || !bytes.Contains(current, []byte("SIGQUIT")) {
		t.Fatal("real runtime crash missing from current file", err)
	}
	// A real runtime crash releases the lifetime rotation lock. Restart must
	// archive its oversized dump, recover the board and keep accepting MCP.
	restarted := startSystemTestDaemonWithEnv(t, binary, dir, root,
		[]string{"DIBS_SERVICE_LOG=1", "DIBS_LOG_RPC=1"})
	restarted.register(t, "rotation-after-crash")
	if !bytes.Contains(restarted.board(t), []byte("rotation-after-crash")) {
		t.Fatal("crash left rotation ownership or board recovery stranded")
	}
	restarted.stop(t)
}

func assertRefusedStartupLeavesRotationOwner(t *testing.T, f *systemTestDaemon, binary, dir string) {
	t.Helper()
	path := filepath.Join(dir, "dibd.log")
	log, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := log.Write(bytes.Repeat([]byte("x"), 512))
	closeErr := log.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatal("setup raw log burst", writeErr, closeErr)
	}
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	second := procexec.Command(ctx, binary, "-allow-parallel", "-dir", dir, "-addr", f.url)
	second.Env = f.cmd.Env
	if out, err := second.CombinedOutput(); err == nil {
		t.Fatalf("setup: second daemon unexpectedly served the same board: %s", out)
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("refused second daemon rotated away the live owner's sink", err)
	}
	b, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(b, []byte("another dibd already runs")) {
		t.Fatalf("setup: second daemon did not reach the actual board-lock refusal: %v %s", err, b)
	}
	f.register(t, "rotation-after-refused-start")
	if !bytes.Contains(f.board(t), []byte("rotation-after-refused-start")) {
		t.Fatal("live daemon stopped serving after a refused startup")
	}
}

func TestRealDaemonConsoleDoesNotAcquirePrivateFile(t *testing.T) {
	root := cliIPCProfile(t)
	dir := filepath.Join(root, "board")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, "dibd")
	buildCLIFixture(t, binary, "../dibd", "-ldflags=-X github.com/agenxy/dibs/internal/privatelog.rotationThreshold=256")
	f := startSystemTestDaemon(t, binary, dir, root)
	f.stop(t)
	if _, err := os.Lstat(filepath.Join(dir, "dibd.log")); !os.IsNotExist(err) {
		t.Fatal("console daemon unexpectedly acquired a private file", err)
	}
}
