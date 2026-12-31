// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/agenxy/dibs/internal/testexec"
)

func TestAppServiceLogTightensExistingPublicLog(t *testing.T) {
	dir := privateServiceLogDir(t)
	path := filepath.Join(dir, "dibd.log")
	const before = "preserved log history\n"
	if err := os.WriteFile(path, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := logPermissionChild(t, dir); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("existing log not private: %v %v", st, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != before+"fixture log continuation\n" {
		t.Fatal("tightening lost log history")
	}
}

func TestAppServiceLogRefusesSymlinkAndHardlink(t *testing.T) {
	for _, kind := range []string{"symlink", "hardlink"} {
		t.Run(kind, func(t *testing.T) {
			dir, outside := privateServiceLogDir(t), filepath.Join(t.TempDir(), "victim")
			if err := os.WriteFile(outside, []byte("untouched"), 0o644); err != nil {
				t.Fatal(err)
			}
			link := os.Link
			if kind == "symlink" {
				link = os.Symlink
			}
			if err := link(outside, filepath.Join(dir, "dibd.log")); err != nil {
				t.Fatal(err)
			}
			if err := logPermissionChild(t, dir); err != nil {
				t.Fatal("unsafe log stopped service initialization")
			}
			st, err := os.Stat(outside)
			if err != nil || st.Mode().Perm() != 0o644 {
				t.Fatal("refusal changed link target")
			}
			data, err := os.ReadFile(outside)
			if err != nil || string(data) != "untouched" {
				t.Fatal("unsafe log target was written")
			}
			paths, err := filepath.Glob(filepath.Join(dir, "dibd.fallback-*.log"))
			if err != nil || len(paths) != 1 {
				t.Fatal("no fresh private fallback log")
			}
			fallback, err := os.ReadFile(paths[0])
			if err != nil || !strings.Contains(string(fallback), "fixture log continuation") {
				t.Fatal("continuation not logged to fallback")
			}
			private, err := os.Stat(paths[0])
			if err != nil || private.Mode().Perm() != 0o600 {
				t.Fatal("fallback is not private")
			}
		})
	}
}

func TestAppServicePanicReachesIndependentCrashLog(t *testing.T) {
	dir := privateServiceLogDir(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestAppServiceLogPermissionChild$")
	cmd.Env = []string{"DIBS_TEST_LOG_PERMISSIONS=" + dir, "DIBS_TEST_LOG_PANIC=1", "PATH=/usr/bin:/bin"}
	if err := cmd.Run(); err == nil {
		t.Fatal("setup: child must panic")
	}
	data, err := os.ReadFile(filepath.Join(dir, "dibd.log"))
	if err != nil || !strings.Contains(string(data), "scratch independent panic") || !strings.Contains(string(data), "goroutine") {
		t.Fatal("panic disappeared after stderr was redirected away")
	}
}

func privateServiceLogDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func logPermissionChild(t *testing.T, dir string) error {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestAppServiceLogPermissionChild$")
	cmd.Env = []string{"DIBS_TEST_LOG_PERMISSIONS=" + dir, "PATH=/usr/bin:/bin"}
	return cmd.Run()
}

func TestAppServiceLogPermissionChild(_ *testing.T) {
	if dir := os.Getenv("DIBS_TEST_LOG_PERMISSIONS"); dir != "" {
		appServiceLogs(dir)
		if os.Getenv("DIBS_TEST_LOG_PANIC") == "1" {
			f, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0o600)
			if err != nil {
				testexec.Exit(52)
			}
			if err := syscall.Dup2(int(f.Fd()), 2); err != nil {
				testexec.Exit(53)
			}
			panic("scratch independent panic")
		}
		_, _ = fmt.Fprintln(os.Stderr, "fixture log continuation")
		testexec.Exit(0)
	}
}
