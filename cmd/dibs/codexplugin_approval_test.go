// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/json"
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
	p.reportHookApproval(&out, nil)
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
		name, changedFile, before, after string
		approved, carry, disabled        bool
	}{
		{"skill documentation", "skills/dibs/SKILL.md", "", "\nAdditional skill help.\n", true, true, false},
		{"hook definition", "hooks.json", "Checking Dibs", "Reading Dibs", true, false, false},
		{"MCP wiring", ".mcp.json", "fixture-dibs", "another-dibs", true, false, false},
		{"unapproved hook", "skills/dibs/SKILL.md", "", "\nAdditional skill help.\n", false, false, false},
		{"disabled approved hook", "skills/dibs/SKILL.md", "", "\nAdditional skill help.\n", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("CODEX_HOME", home)
			if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("[plugins.\"dibs@dibs\"]\nenabled = true\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			files, _, err := plugins.CodexPayload("fixture-dibs", "old")
			if err != nil {
				t.Fatal(err)
			}
			p := codexPluginPlan{home: home, bin: bin}
			legacy, ok := plugins.For("codex")
			if !ok {
				t.Fatal("missing embedded Codex payload")
			}
			legacy.Files[".mcp.json"] = files[".mcp.json"]
			var oldManifest map[string]any
			if err := json.Unmarshal([]byte(legacy.Files[".codex-plugin/plugin.json"]), &oldManifest); err != nil {
				t.Fatal(err)
			}
			oldManifest["hooks"] = "./hooks.json"
			raw, err := json.Marshal(oldManifest)
			if err != nil {
				t.Fatal(err)
			}
			legacy.Files[".codex-plugin/plugin.json"] = string(raw)
			switch tc.changedFile {
			case "hooks.json", ".mcp.json":
				legacy.Files[tc.changedFile] = strings.ReplaceAll(legacy.Files[tc.changedFile], tc.before, tc.after)
			}
			oldVersion, err := plugins.StampCodex(legacy.Files, "old")
			if err != nil {
				t.Fatal(err)
			}
			if err := writePluginFiles(filepath.Join(p.cacheBase(), oldVersion), legacy.Files); err != nil {
				t.Fatal(err)
			}
			if tc.approved {
				approvePluginFixture(t, p)
			}
			if tc.disabled {
				setFixtureHookDisabled(t, home)
			}
			if tc.changedFile == "skills/dibs/SKILL.md" {
				files[tc.changedFile] += tc.after
			}
			version, err := plugins.StampCodex(files, "new")
			if err != nil || oldVersion == version {
				t.Fatalf("restamp did not change bundle: %v", err)
			}
			p.files, p.version, p.source = files, version, filepath.Join(home, "dibs-marketplace", version)
			var out bytes.Buffer
			if err := p.install(&out); err != nil {
				t.Fatal(err)
			}
			want := "need re-trust"
			if tc.carry {
				want = "carried forward prior Dibs hook approval for stop"
			}
			if !strings.Contains(out.String(), want) {
				t.Fatalf("install report does not contain %q: %s", want, out.String())
			}
			if !strings.Contains(out.String(), codexHookMigrationNotice) {
				t.Fatalf("install report omitted the existing-thread migration boundary: %s", out.String())
			}
			if tc.disabled && !strings.Contains(out.String(), "switched off") {
				t.Fatalf("migration did not retain the disabled Stop: %s", out.String())
			}
			if tc.carry {
				assertSchemaRefreshKeepsHookRoot(t, p)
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

func setFixtureHookDisabled(t *testing.T, home string) {
	t.Helper()
	path := filepath.Join(home, "fixture-hook-approval.json")
	raw, err := os.ReadFile(path)
	var state map[string]map[string]any
	if err != nil || json.Unmarshal(raw, &state) != nil {
		t.Fatalf("fixture has no saved hook approval: %v", err)
	}
	state["dibs@dibs:hooks.json:stop:0:0"]["enabled"] = false
	raw, err = json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Enter the real install path twice with different tool schema digests. The
// fixture simulates Codex replacing even a same-version installation, so
// SameFile and the installer marker also catch an unnecessary rewrite.
func assertSchemaRefreshKeepsHookRoot(t *testing.T, p codexPluginPlan) {
	t.Helper()
	hooks, version, err := plugins.CodexHookPayload()
	if err != nil {
		t.Fatal(err)
	}
	base := plugins.CodexComponentCache(p.home, plugins.CodexHooksName)
	path := filepath.Join(base, version)
	before, err := os.Stat(path)
	if err != nil || verifyCodexComponent(base, version, hooks) != nil {
		t.Fatalf("migration did not install the expected hook root: %v", err)
	}
	approvalPath := filepath.Join(p.home, "fixture-hook-approval.json")
	approval, err := os.ReadFile(approvalPath)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(p.home, "companion-installer-called")
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	next, err := plugins.StampCodex(p.files, "next-tool-schema")
	if err != nil || next == p.version {
		t.Fatalf("fixture did not represent a changed tool schema: %v", err)
	}
	p.version, p.source = next, filepath.Join(p.home, "dibs-marketplace", next)
	if err := p.install(io.Discard); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) || verifyCodexComponent(base, version, hooks) != nil {
		t.Fatalf("tool-schema install changed the hook root or bytes: %v", err)
	}
	current, err := os.ReadFile(approvalPath)
	if err != nil || !bytes.Equal(approval, current) {
		t.Fatalf("tool-schema install touched hook approval: %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("tool-schema install invoked the hook installer")
	}
	if receipt := plugins.ReadCodexInstallReceipt(p.home); receipt.Version != next || !receipt.HooksMigrated {
		t.Fatalf("schema refresh did not record exactly the new MCP version and keep the migration receipt: %+v", receipt)
	}
}
