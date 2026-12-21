// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/paths"
)

// The HTTP fixture and executor never register a real macOS background item.
// Enter through configure rather than inferring its behavior from the Swift
// enabled-status branch: an existing registration takes the upgrade path.
func TestConfigureEnabledUnspawnableServiceReregisters(t *testing.T) {
	f := newAppServiceTestFixture(t)
	if err := os.WriteFile(f.state, []byte("enabled"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := paths.WriteServiceDirectory(f.dir); err != nil {
		t.Fatal(err)
	}
	// Before the registration boundary there is no responsive board, just as
	// after the failed boot spawn. The fixture serves only after registration.
	f.unavailable.Store(1000)
	reader, executor := readAppServiceJob, executeAppServiceCommand
	t.Cleanup(func() { readAppServiceJob, executeAppServiceCommand = reader, executor })
	readAppServiceJob = func() ([]byte, error) {
		return launchOutcomeFixture("boot-failed", 1, "spawn failed", "", "\tlast exit code = 78: EX_CONFIG\n\tproperties = partial import | runatload | has LWCR\n"), nil
	}
	var transitions []string
	executeAppServiceCommand = func(cmd *exec.Cmd) ([]byte, error) {
		if cmd.Args[1] != "--service-status" {
			transitions = append(transitions, cmd.Args[1])
		}
		out, err := cmd.CombinedOutput()
		if err == nil && cmd.Args[1] == "--service-register" {
			f.unavailable.Store(0)
		}
		return out, err
	}
	if err := serviceCommand(nil); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(transitions, ","); got != "--service-unregister,--service-register" {
		t.Fatalf("enabled failed job did not refresh in order: %s", got)
	}
}

func TestFirstRegistrationUsesUpgradeReadinessBudgetAndFreshRefusal(t *testing.T) {
	for _, scenario := range []string{"healthy-after-30s", "timeout", "fresh-refusal"} {
		t.Run(scenario, func(t *testing.T) {
			f := newAppServiceTestFixture(t)
			f.unavailable.Store(1000)
			if scenario == "healthy-after-30s" {
				f.unavailable.Store(2)
			}
			now, pause := waitForBoardNow, waitForBoardPause
			reader, executor := readAppServiceJob, executeAppServiceCommand
			t.Cleanup(func() {
				waitForBoardNow, waitForBoardPause, readAppServiceJob, executeAppServiceCommand = now, pause, reader, executor
			})
			fake := time.Unix(0, 0)
			start := fake
			waitForBoardNow = func() time.Time { return fake }
			waitForBoardPause = func(delay time.Duration) {
				if delay != 250*time.Millisecond {
					t.Fatal("readiness changed poll cadence:", delay)
				}
				fake = fake.Add(15 * time.Second)
			}
			registered := false
			executeAppServiceCommand = func(cmd *exec.Cmd) ([]byte, error) {
				out, err := cmd.CombinedOutput()
				if err == nil && cmd.Args[1] == "--service-register" {
					registered = true
				}
				return out, err
			}
			readAppServiceJob = func() ([]byte, error) {
				if !registered {
					return nil, errAppServiceNotLoaded
				}
				if scenario == "fresh-refusal" {
					return launchOutcomeFixture("fresh", 1, "spawn failed", "OS_REASON_CODESIGNING", ""), nil
				}
				return launchOutcomeFixture("new", 1, "running", "", "\tpid = 999\n"), nil
			}
			err := serviceCommand(nil)
			elapsed := fake.Sub(start)
			switch scenario {
			case "healthy-after-30s":
				if err != nil || elapsed != 30*time.Second || f.requests.Load() != 1 {
					t.Fatalf("healthy slow first start refused: %v elapsed=%s requests=%d", err, elapsed, f.requests.Load())
				}
			case "timeout":
				if err == nil || elapsed <= 90*time.Second || elapsed > 120*time.Second || f.requests.Load() != 0 {
					t.Fatalf("wrong initial readiness bound: %v elapsed=%s", err, elapsed)
				}
			case "fresh-refusal":
				if !errors.Is(err, errAppServiceLaunchRefused) || elapsed != 0 || f.requests.Load() != 0 {
					t.Fatalf("fresh refusal waited/reported healthy: %v elapsed=%s", err, elapsed)
				}
			}
		})
	}
}

func TestDoctorDoesNotCallSpawnFailedServiceHealthy(t *testing.T) {
	f := newAppServiceTestFixture(t)
	if err := os.WriteFile(f.state, []byte("enabled"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := paths.WriteServiceDirectory(f.dir); err != nil {
		t.Fatal(err)
	}
	reader, executor := readAppServiceJob, executeAppServiceCommand
	t.Cleanup(func() { readAppServiceJob, executeAppServiceCommand = reader, executor })
	executeAppServiceCommand = func(*exec.Cmd) ([]byte, error) {
		t.Fatal("failed-job diagnosis called ServiceManagement instead of reporting the loaded failure")
		return nil, nil
	}
	readAppServiceJob = func() ([]byte, error) {
		return launchOutcomeFixture("boot-failed", 1, "spawn failed", "", "\tlast exit code = 78: EX_CONFIG\n\tproperties = partial import | runatload | has LWCR\n"), nil
	}
	var diagnosis, repair string
	report := func(what, fix string) { diagnosis, repair = what, fix }
	checkAppService(func(what string) { t.Errorf("failed job reported healthy: %s", what) }, report, report, false)
	if !strings.Contains(diagnosis, "spawn failed") || !strings.Contains(repair, "dibs configure --service") {
		t.Fatalf("missing failed-launch diagnosis and repair: %q %q", diagnosis, repair)
	}
}

// This is the incident after BTM garbage collection, not the enabled case:
// native status lost its record but launchd retained the failed job.
func TestConfigureMissingRecordWithLoadedFailedJobRepairsBeforeRegister(t *testing.T) {
	missingRecordRepairEntry(t, false)
}

func TestUpgradeMissingRecordWithLoadedFailedJobRepairsBeforeRegister(t *testing.T) {
	missingRecordRepairEntry(t, true)
}

func missingRecordRepairEntry(t *testing.T, useUpgrade bool) {
	t.Helper()
	f := newAppServiceTestFixture(t)
	f.unavailable.Store(1000)
	if err := paths.WriteServiceDirectory(f.dir); err != nil {
		t.Fatal(err)
	}
	reader, executor := readAppServiceJob, executeAppServiceCommand
	t.Cleanup(func() { readAppServiceJob, executeAppServiceCommand = reader, executor })
	removed := false
	nativeStarted := false
	process := loadedProcessExecutable
	t.Cleanup(func() { loadedProcessExecutable = process })
	loadedProcessExecutable = func(int) (string, error) { return filepath.Join(f.app, "Contents", "MacOS", "dibd"), nil }
	readAppServiceJob = func() ([]byte, error) {
		if nativeStarted {
			return launchOutcomeFixture("repaired", 1, "running", "", fmt.Sprintf("\tpid = %d\n", appServiceFixturePID(t, f.dir))), nil
		}
		if removed {
			return nil, errAppServiceNotLoaded
		}
		return launchOutcomeFixture("gc-left-job", 1, "spawn failed", "", "\tlast exit code = 78: EX_CONFIG\n"), nil
	}
	var transitions []string
	executeAppServiceCommand = func(cmd *exec.Cmd) ([]byte, error) {
		mode := cmd.Args[1]
		before, readErr := os.ReadFile(f.state)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if mode != "--service-status" {
			transitions = append(transitions, mode)
		}
		out, err := cmd.CombinedOutput()
		if err == nil && mode == "--service-unregister" {
			// The native implementation has nothing to unregister after BTM
			// collected its record. Only the recreated enabled record removes
			// the stale job, as the incident's unified log demonstrated.
			removed = string(before) == "enabled"
		}
		if err == nil && mode == "--service-register" && useUpgrade {
			// An external/manual board may answer during upgrade. This bounds
			// the unfixed control without letting HTTP availability prove that
			// the native job was repaired; the sequence/PID assertions decide.
			f.unavailable.Store(0)
		}
		if err == nil && mode == "--service-register" && removed {
			f.liveManual(t)
			nativeStarted = true
			f.unavailable.Store(0)
		}
		return out, err
	}
	entry := func() error { return serviceCommand(nil) }
	if useUpgrade {
		entry = func() error { return upgrade(upgradeOpts{}) }
	}
	if err := entry(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(transitions, ","); got != "--service-unregister,--service-register,--service-unregister,--service-register" || f.requests.Load() != 1 || !nativeStarted {
		t.Fatalf("missing-record configure reported success without repair/serving: %s, requests=%d", got, f.requests.Load())
	}
}

func TestConfigureStaleJobRepairBoundsAndRefusals(t *testing.T) {
	for _, scenario := range []string{"recreate-removes", "bootout-removes", "live-pid", "unknown-state", "board-locked", "bootout-fails", "bootout-unconfirmed", "wrong-bundle"} {
		t.Run(scenario, func(t *testing.T) {
			f := newAppServiceTestFixture(t)
			f.unavailable.Store(1000)
			if err := paths.WriteServiceDirectory(f.dir); err != nil {
				t.Fatal(err)
			}
			reader, executor, launcher, process := readAppServiceJob, executeAppServiceCommand, runAppLaunchctl, loadedProcessExecutable
			t.Cleanup(func() {
				readAppServiceJob, executeAppServiceCommand, runAppLaunchctl, loadedProcessExecutable = reader, executor, launcher, process
			})
			unregisters, registers, bootouts := 0, 0, 0
			removed, nativeStarted := false, false
			if scenario == "board-locked" {
				release, err := paths.LockBoardDirectory(f.dir)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(release)
			}
			readAppServiceJob = func() ([]byte, error) {
				if nativeStarted {
					return launchOutcomeFixture("repaired", 1, "running", "", fmt.Sprintf("\tpid = %d\n", appServiceFixturePID(t, f.dir))), nil
				}
				if removed {
					return nil, errAppServiceNotLoaded
				}
				if unregisters >= 2 && scenario == "unknown-state" {
					return nil, errors.New("fixture unreadable job")
				}
				extra := "\tlast exit code = 78: EX_CONFIG\n"
				if unregisters >= 2 && scenario == "live-pid" {
					extra += "\tpid = 999\n"
				}
				return launchOutcomeFixture("stale", 1, "spawn failed", "", extra), nil
			}
			loadedProcessExecutable = func(int) (string, error) {
				if scenario == "wrong-bundle" {
					return f.root, nil
				}
				return filepath.Join(f.app, "Contents", "MacOS", "dibd"), nil
			}
			runAppLaunchctl = func(args ...string) ([]byte, error) {
				if len(args) != 2 || args[0] != "bootout" || args[1] != fmt.Sprintf("gui/%d/%s", os.Getuid(), appServiceLabel) {
					t.Fatalf("unsafe service mutation: %v", args)
				}
				bootouts++
				if scenario == "bootout-fails" {
					return nil, errors.New("fixture bootout refused")
				}
				if scenario != "bootout-unconfirmed" {
					removed = true
				}
				return nil, nil
			}
			executeAppServiceCommand = func(cmd *exec.Cmd) ([]byte, error) {
				out, err := cmd.CombinedOutput()
				if err != nil {
					return out, err
				}
				switch cmd.Args[1] {
				case "--service-unregister":
					unregisters++
					if unregisters == 2 && scenario == "recreate-removes" {
						removed = true
					}
				case "--service-register":
					registers++
					if removed {
						f.liveManual(t)
						nativeStarted = true
						f.unavailable.Store(0)
					}
				}
				return out, nil
			}
			var result error
			out := capturedUpgradeOutput(t, func() { result = serviceCommand(nil) })
			if scenario == "recreate-removes" || scenario == "bootout-removes" {
				wantBootouts := 0
				if scenario == "bootout-removes" {
					wantBootouts = 1
				}
				if result != nil || registers != 2 || bootouts != wantBootouts || f.requests.Load() != 1 {
					t.Fatalf("repair did not commit once: %v registers=%d bootouts=%d notices=%d\n%s", result, registers, bootouts, f.requests.Load(), out)
				}
			} else {
				if result == nil || strings.Contains(out, "upgraded:") || f.requests.Load() != 0 {
					t.Fatalf("failed repair reported success: %v\n%s", result, out)
				}
				if (scenario == "live-pid" || scenario == "unknown-state" || scenario == "board-locked") && bootouts != 0 {
					t.Fatalf("unsafe bootout despite %s", scenario)
				}
			}
		})
	}
}
