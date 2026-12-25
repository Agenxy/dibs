// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/procexec"
)

func TestConfigureStoppedRetainedWriterProducesPairedCut(t *testing.T) {
	f := newAppServiceTestFixture(t)
	f.server.Close()
	if err := os.WriteFile(f.state, []byte("enabled"), 0o600); err != nil {
		t.Fatal(err)
	}
	seedOfflineUpgradeBoard(t, f.dir)
	if err := boardbackup.RecordServingBuild(f.dir, "0.0.15"); err != nil {
		t.Fatal(err)
	}
	if err := paths.WriteServiceDirectory(f.dir); err != nil {
		t.Fatal(err)
	}
	previous := boardbackup.UpgradePayloadCache(f.dir)
	if err := os.MkdirAll(previous, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dibs", "dibd"} {
		source := "."
		if name == "dibd" {
			source = "../dibd"
		}
		buildCLIFixture(t, filepath.Join(previous, name), source,
			"-ldflags=-X github.com/agenxy/dibs/internal/build.Version=0.0.15")
	}
	// This private check-only bundle proves pairing/copying, not native service
	// acceptance or a production signature. Only the old Go daemon's read-only
	// check can run inside it; no notifier is opened or registered.
	appDaemon := filepath.Join(previous, "Dibs.app", "Contents", "MacOS", "dibd")
	if err := os.MkdirAll(filepath.Dir(appDaemon), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := copyUpgradeExecutable(filepath.Join(previous, "dibd"), appDaemon, 0o700); err != nil {
		t.Fatal(err)
	}
	candidate := installRealServiceCandidate(t, f)
	old := executeAppServiceCommand
	t.Cleanup(func() { executeAppServiceCommand = old })
	var daemon *exec.Cmd
	executeAppServiceCommand = func(cmd *exec.Cmd) ([]byte, error) {
		out, err := old(cmd)
		if err == nil && len(cmd.Args) == 2 && cmd.Args[1] == "--service-register" {
			daemon = procexec.Command(t.Context(), candidate, "-dir", f.dir, "-addr", f.addr, "-allow-parallel")
			daemon.Env = append(os.Environ(), "DIBS_NOTIFY=off")
			err = daemon.Start()
		}
		return out, err
	}
	t.Cleanup(func() {
		if daemon != nil && daemon.Process != nil {
			_ = daemon.Process.Kill()
			_ = daemon.Wait()
		}
	})
	if err := serviceCommand(nil); err != nil {
		t.Fatal("actual stopped configure:", err)
	}
	cuts, err := filepath.Glob(filepath.Join(boardbackup.UpgradeStore(f.dir), "cut-*"))
	if err != nil || len(cuts) != 1 {
		t.Fatalf("real startup must reuse one paired cut, not add a weaker copy: %v %v", cuts, err)
	}
	cut, err := boardbackup.ReadUpgradeCut(cuts[0])
	if err != nil || !cut.PreviousVerified || cut.PreviousVersion != "0.0.15" || cut.Previous != "payload" {
		t.Fatalf("stopped configure lost the previous software: %+v %v", cut, err)
	}
}

func installRealServiceCandidate(t *testing.T, f *appServiceTestFixture) string {
	t.Helper()
	candidate := filepath.Join(f.home, "candidate", "dibd")
	if err := os.MkdirAll(filepath.Dir(candidate), 0o700); err != nil {
		t.Fatal(err)
	}
	buildCLIFixture(t, candidate, "../dibd", "-ldflags=-X github.com/agenxy/dibs/internal/build.Version=0.0.16")
	// The actual replacement, not the generic service fixture's fixed check,
	// must inspect this real ledger or its absence without changing it.
	for _, target := range []string{f.root, filepath.Join(f.app, "Contents", "MacOS", "dibd")} {
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
		if err := copyUpgradeExecutable(candidate, target, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	sign := procexec.Command(t.Context(), "/usr/bin/codesign", "--force", "--sign", "-", "--timestamp=none", f.app)
	if out, err := sign.CombinedOutput(); err != nil {
		t.Fatalf("sign private service fixture: %v %s", err, out)
	}
	return candidate
}
