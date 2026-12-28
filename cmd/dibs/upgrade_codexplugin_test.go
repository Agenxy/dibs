// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testexec"
)

func TestUpgradePluginFailureIsDiagnosedAndDoesNotBlock(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "codex-fixture")
	buildCLIFixture(t, bin, "./testdata/codexplugin")
	testexec.PrepareExecutable(t, exec.Command(bin, "--version"))
	oldDiscovery := codexPluginExecutable
	t.Cleanup(func() { codexPluginExecutable = oldDiscovery })
	codexPluginExecutable = func() string { return bin }
	for _, mode := range []string{"enabled", "disabled", "absent", "dry", "missing-cli"} {
		t.Run(mode, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("CODEX_HOME", home)
			t.Setenv("DIBS_PLUGIN_FIXTURE", "late-fail")
			codexPluginExecutable = func() string { return bin }
			if mode == "missing-cli" {
				codexPluginExecutable = func() string { return "" }
			}
			if mode != "absent" {
				enabled := "true"
				if mode == "disabled" {
					enabled = "false"
				}
				if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("[plugins.\"dibs@dibs\"]\nenabled = "+enabled+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				root := filepath.Join(home, "plugins", "cache", "dibs", "dibs", "0.0.9")
				if err := os.MkdirAll(root, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, ".mcp.json"), []byte("old"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var out bytes.Buffer
			// Enter the same upgrade operation used before the daemon no-op and
			// cutover decisions. It returns normally on installer failure.
			refreshUpgradeCodexPlugin(&out, mode == "dry")
			if mode == "enabled" || mode == "missing-cli" {
				if !strings.Contains(out.String(), "Continuing the daemon upgrade") || !strings.Contains(out.String(), codexPluginRepair) {
					t.Fatalf("missing independent-upgrade warning/repair: %s", out.String())
				}
				d := &diagnosis{json: true}
				d.checkCodexPluginVersion()
				if d.probs != 1 || d.checks[0].Fix != codexPluginRepair || doctorResult(d.probs, d.warns) == nil {
					t.Fatal("plugin failure is not a doctor error with the repair command")
				}
			} else {
				if _, err := os.Stat(filepath.Join(home, "dibs-marketplace")); !os.IsNotExist(err) {
					t.Fatal("absent/disabled/dry integration was mutated")
				}
				if _, err := os.Stat(filepath.Join(home, "installer-called")); !os.IsNotExist(err) {
					t.Fatal("absent/disabled/dry integration ran installer")
				}
			}
		})
	}
}

// The plugin is content approval, not approval of a Dibs release label. A
// build-only change must leave all approved bytes and the root unchanged.
func TestCodexPluginBuildOnlyChangeKeepsIdenticalPayload(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	first, err := planCodexPlugin("not-run")
	if err != nil {
		t.Fatal(err)
	}
	oldVersion := version
	t.Cleanup(func() { version = oldVersion })
	version = oldVersion + ".next"
	second, err := planCodexPlugin("not-run")
	if err != nil {
		t.Fatal(err)
	}
	if first.version != second.version || first.source != second.source || !reflect.DeepEqual(first.files, second.files) {
		t.Error("a build-only change rewrites plugin content and voids approval")
	}
	var stamp map[string]string
	if err := json.Unmarshal([]byte(second.files[".dibs-tools.json"]), &stamp); err != nil {
		t.Fatal(err)
	}
	if stamp["build"] != "" {
		t.Error("plugin payload still carries a Dibs build stamp")
	}
	// The real tools fingerprint is represented in both the installed manifest
	// root and the self-describing payload stamp; it is not a receipt-only claim.
	if !strings.Contains(first.files[".codex-plugin/plugin.json"], first.version) ||
		!strings.Contains(first.version, "-tools-") || !strings.Contains(first.files[".dibs-tools.json"], "tools_hash") {
		t.Fatal("versioned payload does not carry schema identity")
	}
}

// This enters main's actual upgrade command, reaches planUpgrade/preflight and
// the already-on branch, and proves the plugin job is wired before that branch.
// Removing the refresh call in upgrade makes this guard fail, even though all
// direct installer tests still pass.
func TestActualCurrentDaemonUpgradeAttemptsPluginAndContinuesOnFailure(t *testing.T) {
	cmd, home := currentDaemonUpgradePluginFixture(t)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("actual current-daemon upgrade was blocked by plugin failure: %v %s", err, out)
	}
	for _, want := range []string{"Continuing the daemon upgrade", codexPluginRepair, "nothing to do"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("actual upgrade missed %q: %s", want, out)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "installer-called")); err != nil {
		t.Fatal("actual upgrade never reached the plugin installer:", err)
	}
	if _, err := os.Stat(filepath.Join(home, "dibs-marketplace", "refresh-failed")); err != nil {
		t.Fatal("actual upgrade did not retain doctor failure diagnosis:", err)
	}
}

func TestActualCurrentDaemonUpgradeVerifiesPluginWithStderrWarning(t *testing.T) {
	cmd, home := currentDaemonUpgradePluginFixture(t)
	cmd.Env = append(cmd.Env, "DIBS_PLUGIN_FIXTURE=warn")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("upgrade with a Codex warning failed: %v %s", err, out)
	}
	for _, want := range []string{codexFixturePathWarning, "Codex plugin verified at", "nothing to do"} {
		if !bytes.Contains(out, []byte(want)) {
			t.Fatalf("upgrade missed %q: %s", want, out)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "dibs-marketplace", "receipt.json")); err != nil {
		t.Fatal("upgrade did not save the verified Codex receipt:", err)
	}
}

func currentDaemonUpgradePluginFixture(t *testing.T) (*exec.Cmd, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := cliIPCProfile(t)
	binDir := filepath.Join(root, "bin")
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "dibd"+suffix), b, 0o700); err != nil {
		t.Fatal(err)
	}
	testexec.PrepareExecutable(t, exec.Command(filepath.Join(binDir, "dibd"+suffix), "--dibs-test-prepare"))
	codex := filepath.Join(binDir, "codex-fixture"+suffix)
	buildCLIFixture(t, codex, "./testdata/codexplugin")
	testexec.PrepareExecutable(t, exec.Command(codex, "--version"))
	home := filepath.Join(root, "codex-home")
	oldRoot := filepath.Join(home, "plugins", "cache", "dibs", "dibs", "0.0.9")
	if err := os.MkdirAll(oldRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldRoot, ".mcp.json"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("[plugins.\"dibs@dibs\"]\nenabled = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	cmd := procexec.Command(ctx, exe, "-test.run=^TestCLIUpgradeRecordProcess$", "--", "upgrade")
	cmd.Env = append(os.Environ(), "DIBS_TEST_UPGRADE_RECORD=1", "DIBS_TEST_UPGRADE_BARE=1",
		"DIBS_TEST_PLUGIN_EXECUTABLE="+codex, "DIBS_TEST_PLUGIN_HOME="+home, "DIBS_PLUGIN_FIXTURE=late-fail",
		"DIBS_DIR="+root, "DIBS_ADDR=127.0.0.1:49998", "HOME="+root, "PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"), "DIBS_NOTIFY=off")
	cmd.Env = append(cmd.Env, upgradeFixtureProfile(root)...)
	return cmd, home
}
