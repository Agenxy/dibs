// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDoctorReportsHardlinkedLogAndOldUnitWithoutReload(t *testing.T) {
	home := t.TempDir()
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "board")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("DIBS_DIR", dir)
	outside := filepath.Join(home, "retained-history")
	if err := os.WriteFile(outside, []byte("unchanged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(dir, "dibd.log")); err != nil {
		t.Fatal(err)
	}
	if runtimeGOOS() == "darwin" {
		env := map[string]string{"DIBS_ADDR": "https://127.0.0.1:49778", "DIBS_DIR": dir}
		target, body, _, err := bridgeUnit("darwin", "/recorded/dibs", dir, env)
		if err != nil {
			t.Fatal(err)
		}
		body = strings.Replace(body, "<key>StandardErrorPath</key><string>/dev/null</string>",
			"<key>StandardErrorPath</key><string>"+xmlText(filepath.Join(dir, "host-bridge.log"))+"</string>", 1)
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out, err := captureStdout(t, func() error { return doctor([]string{"--json", "--ipc-preflight"}) })
	if err == nil || !strings.Contains(out, "one link") {
		t.Fatalf("hard-linked log not diagnosed: %v %s", err, out)
	}
	if runtimeGOOS() == "darwin" && (!strings.Contains(out, "dibs host-bridge --service") || !strings.Contains(out, "unload/load")) {
		t.Fatal("old job lacks refresh and load instructions:", out)
	}
	b, err := os.ReadFile(outside)
	if err != nil || string(b) != "unchanged" {
		t.Fatal("diagnosis changed linked history")
	}
}

func TestDoctorBoundedPrivateAuditCannotReportHealthyOnPartialScan(t *testing.T) {
	home := t.TempDir()
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatal(err)
	}
	dir, large := filepath.Join(home, "board"), filepath.Join(home, "backup")
	for _, p := range []string{dir, large} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("DIBS_DIR", dir)
	for i := range privateAuditLimit {
		if err := os.WriteFile(filepath.Join(large, fmt.Sprintf("part-%04d", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out, err := captureStdout(t, func() error { return doctor([]string{"--json", "--ipc-preflight", "--private-path", large}) })
	if err == nil || !strings.Contains(out, "INCOMPLETE") || !strings.Contains(out, `"healthy":false`) {
		t.Fatalf("partial audit looked healthy: %v %s", err, out)
	}
}

func TestDoctorPrivateAuditReportsExistingPublicLogWithoutRepair(t *testing.T) {
	home := t.TempDir()
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".dibs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("DIBS_DIR", dir)
	path := filepath.Join(dir, "dibd.log")
	if err := os.WriteFile(path, []byte("private history"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error { return doctor([]string{"--json", "--ipc-preflight"}) })
	if err == nil || !strings.Contains(out, "private Dibs data") || !strings.Contains(out, "dibd.log") {
		t.Fatalf("production doctor missed exposed log: %v\n%s", err, out)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Fatal("doctor repaired modes")
	}
}

func TestDoctorPrivateAuditIncludesExplicitExternalBackupAndSavedToken(t *testing.T) {
	home := t.TempDir()
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "board")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("DIBS_DIR", dir)
	backup := filepath.Join(home, "backup.age")
	token := filepath.Join(home, "monitor-token")
	for _, path := range []string{backup, token} {
		if err := os.WriteFile(path, []byte("fixture only"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := captureStdout(t, func() error {
		return doctor([]string{
			"--json", "--ipc-preflight",
			"--private-path", backup, "--private-path", token,
		})
	})
	if err == nil || !strings.Contains(out, "backup.age") || !strings.Contains(out, "monitor-token") {
		t.Fatalf("external private files not audited: %v\n%s", err, out)
	}
}
