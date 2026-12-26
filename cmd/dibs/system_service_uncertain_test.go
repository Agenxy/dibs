// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestSystemServiceUncertainMissingPlistDoesNotHideDoctorChecks(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS system job observation")
	}
	for _, reason := range []error{context.DeadlineExceeded, errors.New("unexpected launchctl absence sentence")} {
		t.Run(reason.Error(), func(t *testing.T) {
			p := systemServiceFixture(t)
			if err := os.Remove(filepath.Join(systemLaunchDaemons, p.label()+".plist")); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(p.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			old := readSystemServiceJob
			t.Cleanup(func() { readSystemServiceJob = old })
			calls := 0
			readSystemServiceJob = func(_ string, limit time.Duration) ([]byte, error) {
				calls++
				if limit != 3*time.Second {
					t.Error("doctor changed its bounded diagnostic probe", limit)
				}
				return nil, reason
			}
			out, _ := captureStdout(t, func() error { return doctor([]string{"--json"}) })
			var report doctorReport
			if err := json.Unmarshal([]byte(out), &report); err != nil {
				t.Fatal(err, out)
			}
			warnings := 0
			normalCheck := false
			for _, check := range report.Checks {
				if strings.Contains(check.What, "system service not checked") {
					warnings++
					if check.Level != "warning" {
						t.Error("uncertain absent installation was promoted to a problem", check)
					}
				}
				normalCheck = normalCheck || strings.HasPrefix(check.What, "no local secret at ")
			}
			if warnings != 1 || !normalCheck || calls != 2 {
				t.Fatal("uncertainty suppressed or repeated ordinary doctor checks", warnings, normalCheck, calls, out)
			}
		})
	}
}

func TestSystemServiceUncertainMissingPlistBoundsAndRefusesChanges(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS system job observation")
	}
	for _, scenario := range []string{"timeout", "unknown-sentence", "unrecognized-success"} {
		t.Run(scenario, func(t *testing.T) {
			p := systemServiceFixture(t)
			if err := os.Remove(filepath.Join(systemLaunchDaemons, p.label()+".plist")); err != nil {
				t.Fatal(err)
			}
			reader := readSystemServiceJob
			t.Cleanup(func() { readSystemServiceJob = reader })
			calls := 0
			readSystemServiceJob = func(_ string, limit time.Duration) ([]byte, error) {
				calls++
				if limit != 15*time.Second {
					t.Error("mutator did not receive the longer probe budget", limit)
				}
				switch scenario {
				case "timeout":
					return nil, context.DeadlineExceeded
				case "unknown-sentence":
					return []byte("service absent, changed OS sentence"), errors.New("exit status 113")
				default:
					return []byte("unrecognized successful output"), nil
				}
			}
			for _, args := range [][]string{{"stop"}, {"upgrade", "--dry-run"}, {"configure", "--service"}} {
				_, err := captureStdout(t, func() error { return runCLICommand(args) })
				if err == nil || !strings.Contains(err.Error(), "probe limit 15s") ||
					!strings.Contains(err.Error(), "/bin/launchctl print system/"+systemServiceLabel) {
					t.Fatalf("uncertain mutator did not name its bound and exact corrective call: %v", err)
				}
				if scenario == "timeout" && !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal("timeout cause was lost", err)
				}
				if _, err := os.Lstat(os.Getenv("HOME")); !os.IsNotExist(err) {
					t.Fatal("uncertain mutator reached per-user state", err)
				}
			}
			if calls != 6 {
				t.Fatal("did not inspect each exact system label once per command", calls)
			}
		})
	}
}
