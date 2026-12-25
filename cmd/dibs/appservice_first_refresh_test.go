// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestConfigureFirstRegistrationRefreshPreservesOutcome(t *testing.T) {
	for _, second := range []string{"codesigning", "approval"} {
		t.Run(second, func(t *testing.T) {
			f := newAppServiceTestFixture(t)
			if err := clearServiceOwner(f.app); err != nil {
				t.Fatal(err)
			}
			seedFirstRegistrationSnapshot(t, f)
			f.unavailable.Store(1000) // no board is serving before registration
			reader, execute, manual, wait := readAppServiceJob, executeAppServiceCommand,
				startManualAppRecovery, waitForAppServiceRefresh
			t.Cleanup(func() {
				readAppServiceJob, executeAppServiceCommand = reader, execute
				startManualAppRecovery, waitForAppServiceRefresh = manual, wait
			})
			registers, starts := 0, 0
			readAppServiceJob = func() ([]byte, error) {
				if registers == 0 {
					return nil, errAppServiceNotLoaded
				}
				return launchOutcomeFixture(fmt.Sprint(registers), registers,
					"spawn failed", "OS_REASON_CODESIGNING", ""), nil
			}
			executeAppServiceCommand = func(cmd *exec.Cmd) ([]byte, error) {
				if cmd.Args[1] == "--service-register" {
					registers++
					if registers == 2 && second == "approval" {
						cmd.Env = append(os.Environ(), "DIBS_TEST_APP_SERVICE_RESULT=requires-approval")
					}
					f.unavailable.Store(1000)
				}
				return execute(cmd)
			}
			startManualAppRecovery = func(string, string, string, daemonState) error {
				starts++
				f.liveManual(t)
				f.unavailable.Store(0)
				return nil
			}
			waitForAppServiceRefresh = func(delay time.Duration) {
				if delay != appServiceRefreshResidence || starts != 1 || registers != 1 {
					t.Fatalf("refresh was not the bounded first refusal: %s starts=%d registrations=%d", delay, starts, registers)
				}
				if _, err := fleetSnapshotAt(f.addr); err != nil {
					t.Fatal("no board served during refresh:", err)
				}
			}
			err := configure([]string{"--service"})
			if err == nil || !errors.Is(err, errAppServiceLaunchRefused) || registers != 2 {
				t.Fatalf("refresh lost the first codesigning refusal: registrations=%d err=%v", registers, err)
			}
			if second == "approval" {
				if !errors.Is(err, errAppServiceApprovalPending) || !strings.Contains(err.Error(), "starts automatically after approval") {
					t.Fatalf("refresh lost approval pending: %v", err)
				}
				return
			}
			if starts != 2 || !strings.Contains(err.Error(), "serving unsupervised") ||
				strings.Contains(err.Error(), "board is not running") || strings.Contains(err.Error(), "No Dibs background service") ||
				strings.Contains(err.Error(), "in the foreground") {
				t.Fatalf("error contradicts recovered first registration: starts=%d err=%v", starts, err)
			}
			if _, err := fleetSnapshotAt(f.addr); err != nil || appServiceFixturePID(t, f.dir) == 0 {
				t.Fatalf("recovered first registration is not serving: %v", err)
			}
			state, err := os.ReadFile(f.state)
			if err != nil || string(state) != "enabled" {
				t.Fatalf("fixture lost the retained failed registration: %q %v", state, err)
			}
		})
	}
}
