// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package privatelog

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/procexec"
)

func TestStartupOfAnotherProcessDoesNotStrandTheServingLog(t *testing.T) {
	if role := os.Getenv("DIBS_ROTATION_PROCESS_ROLE"); role != "" {
		rotationProcessChild(t, role)
		return
	}
	dir := privateLogDirectory(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	events, childEvents, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = events.Close() }()
	defer func() { _ = childEvents.Close() }()
	primary := procexec.Command(ctx, os.Args[0], "-test.run=^TestStartupOfAnotherProcessDoesNotStrandTheServingLog$")
	primary.Env = append(os.Environ(), "DIBS_ROTATION_PROCESS_ROLE=primary", "DIBS_LOG_ROTATION_DIR="+dir)
	primary.ExtraFiles = []*os.File{childEvents}
	input, err := primary.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	var output bytes.Buffer
	primary.Stdout, primary.Stderr = &output, &output
	if err := primary.Start(); err != nil {
		t.Fatal(err)
	}
	_ = childEvents.Close()
	done := make(chan error, 1)
	go func() { done <- primary.Wait() }()
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_ = primary.Process.Kill()
			if err := <-done; err != nil {
				t.Logf("disposable primary cleanup: %v", err)
			}
		}
	})
	if ready, err := bufio.NewReader(events).ReadString('\n'); err != nil || ready != "ready\n" {
		t.Fatal("primary setup did not finish", ready, err)
	}
	before, err := os.Lstat(filepath.Join(dir, "dibd.log"))
	if err != nil {
		t.Fatal(err)
	}
	secondary := procexec.Command(ctx, os.Args[0], "-test.run=^TestStartupOfAnotherProcessDoesNotStrandTheServingLog$")
	secondary.Env = append(os.Environ(), "DIBS_ROTATION_PROCESS_ROLE=secondary", "DIBS_LOG_ROTATION_DIR="+dir)
	if out, err := secondary.CombinedOutput(); err != nil {
		t.Fatalf("second startup failed: %v %s", err, out)
	}
	after, err := os.Lstat(filepath.Join(dir, "dibd.log"))
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("nonholder rotated the live owner's log", err)
	}
	if _, err := input.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		stopped = true
		t.Fatal("primary failed", err, output.String())
	}
	stopped = true
	b, err := os.ReadFile(filepath.Join(dir, "dibd.log"))
	if err != nil || !bytes.Contains(b, []byte("primary-final-managed")) ||
		!bytes.Contains(b, []byte("stdout-primary-live")) {
		t.Fatalf("second startup stranded serving descriptors on an old archive: %v %q", err, b)
	}
}

func TestRotationLockContentionDoesNotWaitAndLateOwnerReopensCurrent(t *testing.T) {
	if os.Getenv("DIBS_ROTATION_PROCESS_ROLE") == "late" {
		rotationProcessChild(t, "late")
		return
	}
	dir := privateLogDirectory(t)
	path := filepath.Join(dir, "dibd.log")
	if err := os.WriteFile(path, []byte(strings.Repeat("x", 256)), 0o600); err != nil {
		t.Fatal(err)
	}
	lock, err := localtransport.OpenPrivateLock(filepath.Join(dir, RotationLockName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = paths.UnlockAndClose(lock) }()
	if err := paths.LockExclusive(lock, false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	events, childEvents, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = events.Close() }()
	defer func() { _ = childEvents.Close() }()
	cmd := procexec.Command(ctx, os.Args[0], "-test.run=^TestRotationLockContentionDoesNotWaitAndLateOwnerReopensCurrent$")
	cmd.Env = append(os.Environ(), "DIBS_ROTATION_PROCESS_ROLE=late", "DIBS_LOG_ROTATION_DIR="+dir)
	cmd.ExtraFiles = []*os.File{childEvents}
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = childEvents.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_ = cmd.Process.Kill()
			if err := <-done; err != nil {
				t.Logf("disposable late holder cleanup: %v", err)
			}
		}
	})
	// If Configure waits on the held lock, this event never arrives. The
	// process deadline is only a safety bound, not a sleep/timing assertion.
	if ready, err := bufio.NewReader(events).ReadString('\n'); err != nil || ready != "ready\n" {
		t.Fatal("contended startup blocked instead of appending", ready, err)
	}
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("previous-owner-current\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths.Unlock(lock) // release the previous owner's claim, retaining its inode
	if _, err := input.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		stopped = true
		t.Fatal("late holder failed", err)
	}
	stopped = true
	b, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(b, []byte("previous-owner-current")) ||
		!bytes.Contains(b, []byte("primary-final-managed")) || !bytes.Contains(b, []byte("stdout-primary-live")) {
		t.Fatalf("late holder failed to reopen canonical sink before measuring: %v %q", err, b)
	}
}

func rotationProcessChild(t *testing.T, role string) {
	t.Helper()
	rotationThreshold = "128"
	Configure(os.Getenv("DIBS_LOG_ROTATION_DIR"), "dibd.log")
	if role == "secondary" {
		if _, err := os.Stdout.WriteString("secondary-before-return\n"); err != nil {
			t.Fatal(err)
		}
		return
	}
	if role == "primary" {
		if _, err := os.Stdout.WriteString(strings.Repeat("x", 512)); err != nil {
			t.Fatal(err)
		}
	}
	events := os.NewFile(3, "fixture-events")
	if _, err := events.WriteString("ready\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(os.Stdin, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := Writer().Write([]byte("adopt-trigger\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := Writer().Write([]byte("primary-final-managed\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stdout.WriteString("stdout-primary-live\n"); err != nil {
		t.Fatal(err)
	}
}
