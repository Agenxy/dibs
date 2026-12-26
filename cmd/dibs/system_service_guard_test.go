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
)

func systemServiceFixture(t *testing.T) systemServicePlan {
	t.Helper()
	root := cliIPCProfile(t)
	p := systemServicePlan{
		user: "board_svc", group: "board_svc", home: filepath.Join(root, "home"),
		dir: filepath.Join(root, "board"), program: filepath.Join(root, "program", "dibd"), logs: filepath.Join(root, "logs"),
	}
	old := systemLaunchDaemons
	systemLaunchDaemons = filepath.Join(root, "LaunchDaemons")
	t.Cleanup(func() { systemLaunchDaemons = old })
	if err := os.MkdirAll(systemLaunchDaemons, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(systemLaunchDaemons, p.label()+".plist"), []byte(p.plist()), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DIBS_DIR", p.dir)
	t.Setenv("HOME", filepath.Join(root, "operator-fixture-home"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "operator-fixture-config"))
	t.Setenv("DIBS_NO_UPDATE_CHECK", "1")
	return p
}

func TestSystemServiceCommandsRefuseBeforeEffects(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS service recognition")
	}
	p := systemServiceFixture(t)
	for _, args := range [][]string{
		{"stop"},
		{"upgrade"},
		{"upgrade", "--dry-run"},
		{"upgrade", "--fetch"},
		{"upgrade", "--rollback"},
		{"upgrade", "--resume-rollback"},
		{"upgrade", "--rollback", "--confirm-rollback=stale"},
		{"configure", "--service"},
		{"configure", "--service", "--remove"},
		{"backup", "schedule", "--install"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			_, err := captureStdout(t, func() error { return runCLICommand(args) })
			if err == nil || !strings.Contains(err.Error(), "refused BEFORE") ||
				!strings.Contains(err.Error(), "system/"+systemServiceLabel) || !strings.Contains(err.Error(), "candidate -check BEFORE stop") {
				t.Fatalf("wrong or late refusal: %v", err)
			}
			if _, err := os.Lstat(p.dir); !os.IsNotExist(err) {
				t.Fatalf("refused command touched nonexistent board: %v", err)
			}
			if _, err := os.Lstat(os.Getenv("HOME")); !os.IsNotExist(err) {
				t.Fatalf("refused command reached the per-user registry/config transaction: %v", err)
			}
		})
	}
}

// Same dispatch functions as main, without os.Exit or an unrelated terminal.
func runCLICommand(args []string) error {
	switch args[0] {
	case "stop":
		return stop(args[1:])
	case "upgrade":
		return upgradeCmd(args[1:])
	case "configure":
		return configure(args[1:])
	default:
		return backupCmd(args[1:])
	}
}

func TestSystemServiceUncertainInstallationNeverFallsBack(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS service recognition")
	}
	p := systemServiceFixture(t)
	file := filepath.Join(systemLaunchDaemons, p.label()+".plist")
	if err := os.WriteFile(file, []byte("not a plist"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := stop(nil); err == nil || !strings.Contains(err.Error(), "cannot identify") {
		t.Fatal("malformed system plist fell through to per-user stop:", err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	old := readSystemServiceJob
	t.Cleanup(func() { readSystemServiceJob = old })
	readSystemServiceJob = func(label string, _ time.Duration) ([]byte, error) {
		return []byte("system/" + label + " = {\n\tstate = running\n}\n"), nil
	}
	if err := stop(nil); err == nil || !strings.Contains(err.Error(), "is loaded") {
		t.Fatal("missing file for loaded job fell through to per-user stop:", err)
	}
}

func TestSystemServiceBoardAliasCannotBypassGuard(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS service recognition")
	}
	p := systemServiceFixture(t)
	if err := os.Mkdir(p.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(filepath.Dir(p.dir), "board-alias")
	if err := os.Symlink(p.dir, alias); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DIBS_DIR", alias)
	if err := stop(nil); err == nil || !strings.Contains(err.Error(), "refused BEFORE") {
		t.Fatal("same local board through an alias bypassed the system guard", err)
	}
	t.Setenv("DIBS_DIR", filepath.Join(filepath.Dir(p.dir), "other-board"))
	if p, err := systemServiceOrBackupForBoard(os.Getenv("DIBS_DIR")); err != nil || p != nil {
		t.Fatal("explicitly different local board was mistaken for this service", p, err)
	}
}

func TestSystemServiceBackupAloneNeverInstallsPerUserReplacement(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS service recognition")
	}
	p := systemServiceFixture(t)
	if err := os.Remove(filepath.Join(systemLaunchDaemons, p.label()+".plist")); err != nil {
		t.Fatal(err)
	}
	p.backup, p.hour, p.minute = true, 3, 30
	p.program = filepath.Join(filepath.Dir(p.program), "dibs")
	if err := os.WriteFile(filepath.Join(systemLaunchDaemons, p.label()+".plist"), []byte(p.plist()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := backupCmd([]string{"schedule", "--install"}); err == nil ||
		!strings.Contains(err.Error(), "system/"+systemBackupLabel) {
		t.Fatal("system backup alone fell through to installing a user timer", err)
	}
	out, _ := captureStdout(t, func() error { return doctor([]string{"--json"}) })
	if !strings.Contains(out, "system daily backup exists without a matching system server plan") ||
		strings.Contains(out, "daemon has never run") {
		t.Fatal("doctor failed to recognize the backup-only system installation", out)
	}
}
