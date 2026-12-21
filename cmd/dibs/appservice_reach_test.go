// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/agenxy/dibs/internal/paths"
)

func TestBoardUnavailableNamesLocalSpawnFailureWithoutNativeServiceCalls(t *testing.T) {
	for _, scenario := range []string{"local", "remote", "joined", "different-board", "unknown", "running"} {
		t.Run(scenario, func(t *testing.T) {
			f := newAppServiceTestFixture(t)
			if err := paths.WriteServiceDirectory(f.dir); err != nil {
				t.Fatal(err)
			}
			if scenario == "remote" {
				t.Setenv("DIBS_ADDR", "https://remote.invalid:4777")
			}
			if scenario == "different-board" {
				t.Setenv("DIBS_DIR", t.TempDir())
			}
			if scenario == "joined" {
				if err := os.WriteFile(filepath.Join(f.dir, paths.JoinedHostMode), []byte("fixture"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			executor, reader := executeAppServiceCommand, readAppServiceJob
			t.Cleanup(func() { executeAppServiceCommand, readAppServiceJob = executor, reader })
			executeAppServiceCommand = func(*exec.Cmd) ([]byte, error) { t.Fatal("reach error called ServiceManagement"); return nil, nil }
			readAppServiceJob = func() ([]byte, error) {
				if scenario == "remote" || scenario == "joined" || scenario == "different-board" {
					t.Fatal("unrelated target inspected local production job")
				}
				if scenario == "unknown" {
					return nil, errors.New("fixture unknown")
				}
				if scenario == "running" {
					return launchOutcomeFixture("job", 2, "running", "", "\tpid = 999\n"), nil
				}
				return launchOutcomeFixture("stale", 1, "spawn failed", "", "\tlast exit code = 78: EX_CONFIG\n"), nil
			}
			err := reachErr(syscall.ECONNREFUSED)
			if !errors.Is(err, syscall.ECONNREFUSED) {
				t.Fatal("lost underlying error:", err)
			}
			want := scenario == "local"
			if strings.Contains(err.Error(), "spawn failed") != want || strings.Contains(err.Error(), "dibs configure --service") != want {
				t.Fatalf("misattributed reach error: %s: %v", scenario, err)
			}
		})
	}
}
