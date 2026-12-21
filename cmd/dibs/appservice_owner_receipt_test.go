// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/paths"
)

func TestEveryServiceModeRefusesUnselectedCopyBeforeExecutingNotifier(t *testing.T) {
	f := newAppServiceTestFixture(t)
	if err := paths.WriteServiceDirectory(f.dir); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(f.home, "other", "Dibs.app")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := selectServiceOwner(other); err != nil {
		t.Fatal(err)
	}
	executor := executeAppServiceCommand
	t.Cleanup(func() { executeAppServiceCommand = executor })
	executeAppServiceCommand = func(*exec.Cmd) ([]byte, error) {
		t.Fatal("non-owner invoked notifier (even status can relocate the production record)")
		return nil, nil
	}
	for _, mode := range []string{"status", "register", "unregister"} {
		if _, err := appServiceCall(f.app, mode); !errors.Is(err, errAppServiceNotOwner) {
			t.Errorf("%s non-owner refusal: %v", mode, err)
		}
	}
	var explanation string
	checkAppService(func(string) { t.Fatal("non-owner doctor claimed healthy") },
		func(_, fix string) { explanation = fix }, func(_, fix string) { explanation = fix }, false)
	if !strings.Contains(explanation, other) {
		t.Fatalf("non-owner doctor did not identify selected installed app: %s", explanation)
	}
}

func TestMissingOwnerNeverAdoptsOnStatus(t *testing.T) {
	f := newAppServiceTestFixture(t)
	file, err := serviceOwnerFile()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	executor := executeAppServiceCommand
	t.Cleanup(func() { executeAppServiceCommand = executor })
	executeAppServiceCommand = func(*exec.Cmd) ([]byte, error) {
		t.Fatal("unrecorded status called notifier")
		return nil, nil
	}
	if _, err := appServiceCall(f.app, "status"); !errors.Is(err, errAppServiceNotOwner) {
		t.Fatal("missing owner status:", err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("read-only status adopted an owner:", err)
	}
}

func TestExplicitConfigureRepairsMalformedOwnerWithoutQueryingIt(t *testing.T) {
	f := newAppServiceTestFixture(t)
	file, err := serviceOwnerFile()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("broken receipt"), 0o600); err != nil {
		t.Fatal(err)
	}
	executor := executeAppServiceCommand
	t.Cleanup(func() { executeAppServiceCommand = executor })
	executeAppServiceCommand = func(cmd *exec.Cmd) ([]byte, error) {
		if _, err := readServiceOwner(); err != nil {
			t.Fatal("malformed intent authorized a native query:", err)
		}
		return cmd.CombinedOutput()
	}
	if err := serviceCommand(nil); err != nil {
		t.Fatal("explicit repair failed:", err)
	}
	if err := requireServiceOwner(f.app); err != nil {
		t.Fatal("repair did not select installed app:", err)
	}
}

func TestRemovalDecidesOwnershipBeforeStoppingAndClearsReceipt(t *testing.T) {
	for _, scenario := range []string{"current", "missing", "missing-owner-app", "different-live-owner"} {
		t.Run(scenario, func(t *testing.T) {
			f := newAppServiceTestFixture(t)
			if err := paths.WriteServiceDirectory(f.dir); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f.state, []byte("enabled"), 0o600); err != nil {
				t.Fatal(err)
			}
			stopped := f.liveManual(t)
			file, err := serviceOwnerFile()
			if err != nil {
				t.Fatal(err)
			}
			other := filepath.Join(f.home, "other", "Dibs.app")
			switch scenario {
			case "missing":
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
			case "missing-owner-app", "different-live-owner":
				if err := os.MkdirAll(other, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := selectServiceOwner(other); err != nil {
					t.Fatal(err)
				}
				if scenario == "missing-owner-app" {
					if err := os.Remove(other); err != nil {
						t.Fatal(err)
					}
				}
			}
			beforeOwner, err := readServiceOwner()
			if err != nil {
				t.Fatal(err)
			}
			err = serviceCommand([]string{"--remove"})
			if scenario == "different-live-owner" {
				if err == nil {
					t.Fatal("removal adopted a different existing owner")
				}
				select {
				case <-stopped:
					t.Fatal("ownership refusal stopped the board")
				default:
				}
				if owner, readErr := readServiceOwner(); readErr != nil || owner != beforeOwner {
					t.Fatalf("refusal changed owner: %q %v", owner, readErr)
				}
				return
			}
			if err != nil {
				t.Fatal("explicit removal failed:", err)
			}
			select {
			case <-stopped:
			default:
				t.Fatal("confirmed removal left the old process")
			}
			if _, err := os.Stat(file); !os.IsNotExist(err) {
				t.Fatal("confirmed removal retained receipt:", err)
			}
			if pin, found, err := paths.PinnedService(); err != nil || !found || pin.Dir != f.dir {
				t.Fatalf("removal lost board pin: %+v %v %v", pin, found, err)
			}
		})
	}
}

func TestRemovalKeepsOwnerUntilJobAbsenceIsConfirmed(t *testing.T) {
	for _, scenario := range []string{"loaded", "unknown"} {
		t.Run(scenario, func(t *testing.T) {
			f := newAppServiceTestFixture(t)
			if err := os.WriteFile(f.state, []byte("enabled"), 0o600); err != nil {
				t.Fatal(err)
			}
			owner, err := readServiceOwner()
			if err != nil {
				t.Fatal(err)
			}
			reader := readAppServiceJob
			t.Cleanup(func() { readAppServiceJob = reader })
			readAppServiceJob = func() ([]byte, error) {
				if scenario == "unknown" {
					return nil, errors.New("probe unavailable")
				}
				return launchOutcomeFixture("old", 1, "not running", "", ""), nil
			}
			if err := serviceCommand([]string{"--remove"}); err == nil || !strings.Contains(err.Error(), "removal is unconfirmed") {
				t.Fatal("uncertain removal claimed success:", err)
			}
			if after, err := readServiceOwner(); err != nil || after != owner {
				t.Fatalf("uncertain removal cleared ownership: %q %v", after, err)
			}
			body, err := os.ReadFile(f.trace)
			if err != nil || !strings.Contains(string(body), `"mode":"unregister"`) || strings.Contains(string(body), `"mode":"register"`) {
				t.Fatalf("removal did not unregister or tried registering: %v %s", err, body)
			}
		})
	}
}
