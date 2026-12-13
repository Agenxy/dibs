// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/plugins"
	"github.com/agenxy/dibs/internal/testexec"
)

func TestPluginApprovalProbeReadsTheInstallerHome(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "codex-fixture")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, "./testdata/codexplugin").CombinedOutput(); err != nil {
		t.Fatalf("fixture: %v %s", err, out)
	}
	testexec.PrepareExecutable(t, exec.Command(bin, "--version"))
	processHome, installedHome := t.TempDir(), t.TempDir()
	t.Setenv("CODEX_HOME", processHome)
	t.Setenv("DIBS_HOOK_FIXTURE_STATUS", "modified")
	p := &codexPluginPlan{home: installedHome, bin: bin}
	var out bytes.Buffer
	p.reportHookApproval(&out, priorHookApproval{})
	if !strings.Contains(out.String(), "dibs codex-hooks --trust") {
		t.Errorf("probe omitted real approval result: %s", out.String())
	}
	if _, err := os.Stat(filepath.Join(installedHome, "hooks-listed")); err != nil {
		t.Fatal("probe did not read the installer home:", err)
	}
	if _, err := os.Stat(filepath.Join(processHome, "hooks-listed")); !os.IsNotExist(err) {
		t.Error("probe borrowed unrelated process-global Codex state")
	}
}

func TestPluginInstallCarriesOnlyPriorApprovalForUnchangedHooks(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "codex-fixture")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, "./testdata/codexplugin").CombinedOutput(); err != nil {
		t.Fatalf("fixture: %v %s", err, out)
	}
	testexec.PrepareExecutable(t, exec.Command(bin, "--version"))
	t.Setenv("DIBS_TEST_APPROVAL_REFRESH", "1")
	for _, tc := range []struct {
		name, changedFile, before, after, reason string
		approved, carry, fail                    bool
	}{
		{"skill documentation", "skills/dibs/SKILL.md", "", "\nAdditional skill help.\n", "", true, true, false},
		{"hook definition", "hooks.json", "Checking Dibs", "Reading Dibs", "hook bytes differ from the shipped declaration", true, false, false},
		{"MCP wiring", ".mcp.json", "fixture-dibs", "another-dibs", "MCP wiring changed", true, false, false},
		{"unapproved hook", "skills/dibs/SKILL.md", "", "\nAdditional skill help.\n", "no enabled trusted Dibs hook", false, false, false},
		{"failed publication", "skills/dibs/SKILL.md", "", "\nAdditional skill help.\n", "", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("CODEX_HOME", home)
			if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("[plugins.\"dibs@dibs\"]\nenabled = true\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			files, version, err := plugins.CodexPayload("fixture-dibs", "old")
			if err != nil {
				t.Fatal(err)
			}
			p := codexPluginPlan{
				home: home, bin: bin, version: version, files: files,
				source: filepath.Join(home, "dibs-marketplace", version),
			}
			if err := p.install(io.Discard); err != nil {
				t.Fatal(err)
			}
			if tc.approved {
				approvePluginFixture(t, p)
			}
			oldVersion := p.version
			statePath := filepath.Join(home, "fixture-hook-approval.json")
			prior, err := os.ReadFile(statePath)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if tc.before == "" {
				files[tc.changedFile] += tc.after
			} else {
				files[tc.changedFile] = strings.ReplaceAll(files[tc.changedFile], tc.before, tc.after)
			}
			version, err = plugins.StampCodex(files, "new")
			if err != nil || p.version == version {
				t.Fatalf("restamp did not change bundle: %v", err)
			}
			p.version, p.source = version, filepath.Join(home, "dibs-marketplace", version)
			t.Setenv("DIBS_TEST_APPROVAL_PENDING_SOURCE", p.source)
			if tc.fail {
				t.Setenv("DIBS_PLUGIN_FIXTURE", "late-fail")
			}
			var out bytes.Buffer
			installErr := p.install(&out)
			if (installErr != nil) != tc.fail {
				t.Fatalf("install error = %v, want failure %t", installErr, tc.fail)
			}
			published, err := os.ReadFile(filepath.Join(home, "approval-at-publication"))
			if err != nil {
				t.Fatal(err)
			}
			if tc.fail {
				current, err := os.ReadFile(statePath)
				if err != nil || !bytes.Equal(prior, current) || bytes.Equal(prior, published) {
					t.Fatalf("failed publication did not restore its earlier approval: %v", err)
				}
				if _, err := os.Stat(filepath.Join(p.cacheBase(), oldVersion, "hooks.json")); err != nil {
					t.Fatal("failed publication did not restore the active plugin", err)
				}
				return
			}
			if tc.carry {
				current, err := os.ReadFile(statePath)
				if err != nil || bytes.Equal(prior, current) {
					t.Fatalf("setup: Codex did not record the updated approval: %v", err)
				}
				if !bytes.Equal(published, current) {
					t.Error("Codex could observe the new plugin before its approval was saved")
				}
			} else if !bytes.Equal(published, prior) {
				t.Error("the installer changed approval for an ineligible hook")
			}
			want := "need re-trust"
			if tc.carry {
				want = "carried forward prior Dibs hook approval for stop"
			}
			if !strings.Contains(out.String(), want) {
				t.Fatalf("install report does not contain %q: %s", want, out.String())
			}
			if !tc.carry {
				for _, required := range []string{"WARNING:", tc.reason, "dibs codex-hooks --trust"} {
					if !strings.Contains(out.String(), required) {
						t.Errorf("install report does not contain %q: %s", required, out.String())
					}
				}
			}
			if tc.carry && !strings.Contains(out.String(), "Already-loaded ChatGPT threads may keep stale hooks") {
				t.Fatalf("install report omitted the existing-thread reload boundary: %s", out.String())
			}
		})
	}
}

func approvePluginFixture(t *testing.T, p codexPluginPlan) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	app, err := startAppServerForHome(ctx, p.bin, p.home)
	if err != nil {
		t.Fatal(err)
	}
	defer app.close()
	hooks, err := app.dibsHooks()
	if err != nil || len(hooks) != 1 || hooks[0].TrustStatus != "untrusted" {
		t.Fatalf("fixture's initial hook: %v / %v", hooks, err)
	}
	if err := app.trust(hooks); err != nil {
		t.Fatal(err)
	}
	if hooks, err := app.dibsHooks(); err != nil || len(hooks) != 1 || hooks[0].TrustStatus != "trusted" {
		t.Fatalf("fixture did not record prior approval: %v / %v", hooks, err)
	}
}
