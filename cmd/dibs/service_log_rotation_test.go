// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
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
	f := startSystemTestDaemon(t, binary, dir, root, "DIBS_SERVICE_LOG=1", "DIBS_LOG_RPC=1", "GOTRACEBACK=single")
	for i := range 12 {
		f.register(t, fmt.Sprintf("rotation-agent-%d", i))
	}
	if !bytes.Contains(f.board(t), []byte("rotation-agent-11")) {
		t.Fatal("daemon did not keep serving actual MCP writes across rotations")
	}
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
		if len(b) > 256+largest {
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
			entry.Name() != names[2] && entry.Name() != names[3] {
			t.Fatal("retained more than three older files", entry.Name())
		}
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
