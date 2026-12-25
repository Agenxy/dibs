// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/procexec"
)

func TestConfigureEmptyFirstRegistrationIsUnchanged(t *testing.T) {
	// Missing folders already enter through the real registration boundary in
	// TestWritingAServiceUnitCreatesTheDataDirectory.
	for _, kind := range []string{"missing-ledger", "empty-ledger"} {
		t.Run(kind, func(t *testing.T) {
			f := newAppServiceTestFixture(t)
			if err := clearServiceOwner(f.app); err != nil {
				t.Fatal(err)
			}
			if kind == "empty-ledger" {
				if err := os.WriteFile(filepath.Join(f.dir, "ledger.jsonl"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			out, err := captureStdout(t, func() error { return configure([]string{"--service"}) })
			if err != nil || !strings.Contains(out, "background service is enabled") || strings.Contains(out, "checking that") {
				t.Fatalf("empty install changed route: %v\n%s", err, out)
			}
			pin, found, err := paths.PinnedService()
			if err != nil || !found || pin.Dir != f.dir || f.requests.Load() != 1 {
				t.Fatalf("first registration lost pin/consent request: %+v %v %v", pin, found, err)
			}
		})
	}
}

func TestConfigureFirstRegistrationRefusesUnusableLedger(t *testing.T) {
	for _, kind := range []string{"directory", "symlink", "unreadable", "lookup-error"} {
		t.Run(kind, func(t *testing.T) {
			f := newAppServiceTestFixture(t)
			if err := clearServiceOwner(f.app); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(f.dir, "ledger.jsonl")
			switch kind {
			case "directory":
				if err := os.Mkdir(file, 0o700); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink(filepath.Join(f.dir, "node_id"), file); err != nil {
					t.Fatal(err)
				}
			case "unreadable":
				if os.Geteuid() == 0 {
					t.Skip("root bypasses the unreadable-file fixture")
				}
				if err := os.WriteFile(file, nil, 0o000); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(file, 0o600) })
				if opened, err := os.Open(file); err == nil {
					_ = opened.Close()
					t.Fatal("setup did not make the empty ledger unreadable")
				}
			case "lookup-error":
				parent := filepath.Join(f.dir, "not-a-directory")
				if err := os.WriteFile(parent, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("DIBS_DIR", filepath.Join(parent, "board"))
			}
			err := configure([]string{"--service"})
			if err == nil || !strings.Contains(err.Error(), "ledger") {
				t.Fatalf("unusable ledger did not fail inspection: %v", err)
			}
			assertNoFirstRegistrationMutation(t, f)
		})
	}
}

func assertNoFirstRegistrationMutation(t *testing.T, f *appServiceTestFixture) {
	t.Helper()
	if _, found, err := paths.PinnedService(); err != nil || found {
		t.Fatalf("refusal wrote a directory pin: found=%v err=%v", found, err)
	}
	if owner, err := readServiceOwner(); err != nil || owner != "" {
		t.Fatalf("refusal selected an owner: %q %v", owner, err)
	}
	trace, err := os.ReadFile(f.trace)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if strings.Contains(string(trace), `"mode":"register"`) || strings.Contains(string(trace), `"mode":"unregister"`) {
		t.Fatalf("refusal changed the native service: %s", trace)
	}
}

func TestConfigureExistingFirstRegistrationKeepsApprovalPending(t *testing.T) {
	for _, mode := range []string{"status", "flag"} {
		t.Run(mode, func(t *testing.T) { configureApprovalPending(t, mode) })
	}
}

func configureApprovalPending(t *testing.T, mode string) {
	t.Helper()
	f := newAppServiceTestFixture(t)
	f.server.Close() // no serving daemon exists before or during approval
	if err := clearServiceOwner(f.app); err != nil {
		t.Fatal(err)
	}
	seedOfflineUpgradeBoard(t, f.dir)
	wantState := "requires-approval"
	if mode == "status" {
		t.Setenv("DIBS_TEST_APP_SERVICE_RESULT", wantState)
	} else {
		wantState = "enabled"
		execute := executeAppServiceCommand
		t.Cleanup(func() { executeAppServiceCommand = execute })
		executeAppServiceCommand = func(cmd *exec.Cmd) ([]byte, error) {
			out, err := execute(cmd)
			if err == nil && cmd.Args[1] == "--service-register" {
				return json.Marshal(appServiceStatus{Status: "enabled", ApprovalRequired: true})
			}
			return out, err
		}
	}
	err := configure([]string{"--service"})
	if !errors.Is(err, errAppServiceApprovalPending) || !strings.Contains(err.Error(), "starts automatically after approval") {
		t.Fatalf("pending approval lost its actionable error: %v", err)
	}
	state, readErr := os.ReadFile(f.state)
	t.Logf("pending registration state=%q configure=%v", state, err)
	if readErr != nil || string(state) != wantState {
		t.Fatalf("approval pending was unregistered: state=%q read=%v configure=%v", state, readErr, err)
	}
	if pin, found, err := paths.PinnedService(); err != nil || !found || pin.Dir != f.dir {
		t.Fatalf("approval pending lost the startup directory: %+v %v %v", pin, found, err)
	}
	wantOwner, err := filepath.EvalSymlinks(f.app)
	if err != nil {
		t.Fatal(err)
	}
	if owner, err := readServiceOwner(); err != nil || owner != wantOwner {
		t.Fatalf("approval pending lost its selected app owner: %q %v", owner, err)
	}
}

func TestConfigureExistingFirstRegistrationTimeoutReportsRemoval(t *testing.T) {
	f := newAppServiceTestFixture(t)
	f.server.Close()
	if err := clearServiceOwner(f.app); err != nil {
		t.Fatal(err)
	}
	seedOfflineUpgradeBoard(t, f.dir)
	now, pause := waitForBoardNow, waitForBoardPause
	t.Cleanup(func() { waitForBoardNow, waitForBoardPause = now, pause })
	fake := time.Unix(0, 0)
	waitForBoardNow = func() time.Time { return fake }
	waitForBoardPause = func(time.Duration) { fake = fake.Add(30 * time.Second) }
	err := configure([]string{"--service"})
	if err == nil || !strings.Contains(err.Error(), "No Dibs background service is registered") ||
		!strings.Contains(err.Error(), "dibs configure --service") {
		t.Fatalf("failed first cutover hid removal/retry: %v", err)
	}
	state, readErr := os.ReadFile(f.state)
	if readErr != nil || string(state) != "not-registered" {
		t.Fatalf("failed first cutover kept a registered service: %q %v", state, readErr)
	}
	if _, found, err := paths.PinnedService(); err != nil || found {
		t.Fatalf("failed first cutover kept its new pin: %v %v", found, err)
	}
}

func TestConfigureEmptyLedgerWithSnapshotUsesUpgrade(t *testing.T) {
	f := newAppServiceTestFixture(t)
	seedFirstRegistrationSnapshot(t, f)
	out, err := captureStdout(t, func() error { return configure([]string{"--service"}) })
	if err != nil || !strings.Contains(out, "checking that") || strings.Contains(out, "background service is enabled") {
		t.Fatalf("empty tail hid snapshot state from upgrade: %v\n%s", err, out)
	}
}

func TestConfigureMissingLedgerWithSnapshotChecksWithoutWriting(t *testing.T) {
	f := newAppServiceTestFixture(t)
	f.server.Close()
	if err := clearServiceOwner(f.app); err != nil {
		t.Fatal(err)
	}
	seedFirstRegistrationSnapshot(t, f)
	file := filepath.Join(f.dir, "ledger.jsonl")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	candidate := installRealServiceCandidate(t, f)
	check := procexec.Command(t.Context(), candidate, "-check", "-dir", f.dir, "-addr", f.addr)
	out, err := check.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "there is nothing to check") {
		t.Fatalf("real missing-ledger check changed its refusal: %v %s", err, out)
	}
	if _, err := os.Lstat(file); !os.IsNotExist(err) {
		t.Fatalf("candidate check created the missing ledger: %v", err)
	}
	err = configure([]string{"--service"})
	if err == nil || !strings.Contains(err.Error(), "there is nothing to check") {
		t.Fatalf("configure did not preserve the real candidate's refusal: %v", err)
	}
	if _, err := os.Lstat(file); !os.IsNotExist(err) {
		t.Fatalf("configure created the missing ledger: %v", err)
	}
	assertNoFirstRegistrationMutation(t, f)
}

func seedFirstRegistrationSnapshot(t *testing.T, f *appServiceTestFixture) {
	t.Helper()
	box, err := ledger.LoadOrCreateKey(filepath.Join(f.dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	const node = "app-service-fixture"
	l, err := ledger.Open(filepath.Join(f.dir, "ledger.jsonl"), node, box)
	if err != nil {
		t.Fatal(err)
	}
	state := core.NewState(node, core.DefaultLimits())
	op := &core.Op{Kind: core.OpRegister, Name: "snapshot-only", NewToken: "snapshot-fixture-token"}
	now := time.Now()
	if _, _, err := state.Apply(op, now); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(state.Serial, now, op); err != nil {
		t.Fatal(err)
	}
	l.KeepHistory(time.Nanosecond)
	_, replayErr := l.Replay(core.NewState(node, core.DefaultLimits()))
	if err := l.Close(); err != nil || replayErr != nil {
		t.Fatalf("snapshot setup: replay=%v close=%v", replayErr, err)
	}
	info, err := os.Stat(filepath.Join(f.dir, "ledger.jsonl"))
	header, present, anchorErr := ledger.SnapshotAnchor(filepath.Join(f.dir, "ledger.jsonl"))
	if err != nil || info.Size() != 0 || anchorErr != nil || !present || header.Serial != 1 {
		t.Fatalf("setup needs real snapshot and empty tail: %v %+v %v %v", err, header, present, anchorErr)
	}
}
