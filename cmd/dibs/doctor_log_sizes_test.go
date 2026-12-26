// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/privatelog"
)

func TestDoctorReportsCurrentAndRetainedLogSizesWithoutRotation(t *testing.T) {
	home := cliIPCProfile(t)
	dir := filepath.Join(home, "board")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("DIBS_DIR", dir)
	before := map[string]os.FileInfo{}
	for i, name := range privatelog.ServiceLogNames() {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(strings.Repeat("x", i+10)), 0o600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		before[path] = info
	}
	out, err := captureStdout(t, func() error { return doctor([]string{"--json", "--ipc-preflight"}) })
	if err != nil || !strings.Contains(out, "dibd.log=10 bytes") ||
		!strings.Contains(out, "dibd.log.3=13 bytes") || !strings.Contains(out, "total=46 bytes") {
		t.Fatalf("production doctor size report: %v: %s", err, out)
	}
	for path, info := range before {
		after, err := os.Lstat(path)
		if err != nil || !os.SameFile(info, after) || info.Size() != after.Size() || info.Mode() != after.Mode() {
			t.Fatal("doctor mutated log", path, err)
		}
	}
	if err := os.Link(filepath.Join(dir, "dibd.log.3"), filepath.Join(home, "retained-alias")); err != nil {
		t.Fatal(err)
	}
	out, err = captureStdout(t, func() error { return doctor([]string{"--json", "--ipc-preflight"}) })
	if err == nil || !strings.Contains(out, "dibd.log.3=UNKNOWN") || !strings.Contains(out, "total UNKNOWN") ||
		!strings.Contains(out, "one link") {
		t.Fatalf("unsafe archive treated as known/healthy: %v: %s", err, out)
	}
}
