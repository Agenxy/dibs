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
