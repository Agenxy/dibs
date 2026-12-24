// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/agenxy/dibs/internal/paths"
)

func TestRollbackMoveResumesEveryRenameBoundary(t *testing.T) {
	for _, phase := range []string{"before", "outgoing-moved", "installed"} {
		t.Run(phase, func(t *testing.T) {
			dir := t.TempDir()
			move := rollbackMove{
				Live: filepath.Join(dir, "live"), Old: filepath.Join(dir, "newer"),
				Staged: filepath.Join(dir, "staged"), HadOld: true, HasNew: true,
			}
			writeRollbackTestFile(t, move.Live, "newer")
			writeRollbackTestFile(t, move.Staged, "previous")
			if phase != "before" {
				if err := os.Rename(move.Live, move.Old); err != nil {
					t.Fatal(err)
				}
			}
			if phase == "installed" {
				if err := os.Rename(move.Staged, move.Live); err != nil {
					t.Fatal(err)
				}
			}
			if err := move.apply(); err != nil {
				t.Fatal(err)
			}
			if err := move.apply(); err != nil {
				t.Fatal("retry did not preserve the completed move:", err)
			}
			assertRollbackTestFile(t, move.Old, "newer")
			assertRollbackTestFile(t, move.Live, "previous")
			if _, err := os.Stat(move.Staged); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("incoming fixture was not consumed", err)
			}
		})
	}
}

func TestRollbackMoveKeepsBothGenerationsWhenDestinationWasOccupied(t *testing.T) {
	dir := t.TempDir()
	move := rollbackMove{
		Live: filepath.Join(dir, "live"), Old: filepath.Join(dir, "newer"),
		Staged: filepath.Join(dir, "staged"), HadOld: true, HasNew: true,
	}
	writeRollbackTestFile(t, move.Live, "unexpected")
	writeRollbackTestFile(t, move.Old, "newer")
	writeRollbackTestFile(t, move.Staged, "previous")
	if err := move.apply(); err == nil {
		t.Fatal("an occupied rollback destination was accepted")
	}
	assertRollbackTestFile(t, move.Live, "unexpected")
	assertRollbackTestFile(t, move.Old, "newer")
	assertRollbackTestFile(t, move.Staged, "previous")
}

func TestRollbackStartRefreshesTheRegistryAfterStopping(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, "board")
	bin := filepath.Join(home, "bin")
	for _, path := range []string{dir, bin, rollbackRoot(dir)} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	installed := filepath.Join(bin, "dibd")
	writeRollbackTestFile(t, installed, "older daemon")
	writeRollbackTestFile(t, filepath.Join(bin, "dibs"), "older CLI")
	daemonDigest, err := upgradeDigest(installed)
	if err != nil {
		t.Fatal(err)
	}
	cliDigest, err := upgradeDigest(filepath.Join(bin, "dibs"))
	if err != nil {
		t.Fatal(err)
	}
	release, err := paths.Claim(paths.Daemon{PID: os.Getpid(), Dir: dir, Addr: "127.0.0.1:4321"}, false)
	if err != nil {
		t.Fatal(err)
	}
	old := runningDaemon(dir)
	release()
	if old.pid == 0 || runningDaemon(dir).pid != 0 {
		t.Fatal("fixture did not observe the writer before and after stop")
	}

	started := errors.New("test reached the restart")
	skipped := errors.New("test reached confirmation without restarting")
	j := rollbackJournal{
		Dir: dir, Installed: installed, Replaced: "0.0.44", PreviousDaemon: daemonDigest, PreviousCLI: cliDigest,
	}
	p := plan{
		dir: dir, installed: installed, running: old,
		start:         func(_, _, _ string, _ daemonState) error { return started },
		launchFailure: func() error { return skipped },
	}
	if err := j.startRestored(&p); !errors.Is(err, started) {
		t.Fatalf("rollback did not attempt to start the restored daemon: %v", err)
	}
}

func writeRollbackTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertRollbackTestFile(t *testing.T, path, want string) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil || string(body) != want {
		t.Fatalf("%s = %q, want %q: %v", filepath.Base(path), body, want, err)
	}
}
