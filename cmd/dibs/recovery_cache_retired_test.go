// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func retiredCacheFixtureMarker() string {
	return `{"name":"worker","backup":"recovery-cache-before-retirement-fixture.json","sha256":"` +
		strings.Repeat("a", 64) + `"}`
}

func TestRetiredRecoveryNameRefusesImplicitMintBeforeRegister(t *testing.T) {
	f := newRecoveryStdio(t)
	writeNamedRecoveryCache(t, f.dir, scopedNonceStore, map[string]string{
		"retired-name:v1:worker": retiredCacheFixtureMarker(),
		"retained-nonce:v1:" + fmtNonceDigest("fixture-retained-value"): "fixture-retained-value",
	})
	result := f.call("register", map[string]any{"name": "worker", "cwd": t.TempDir()})
	errorText := fmt.Sprint(result["rpc_error"])
	if !strings.Contains(errorText, "E_NONCE_CACHE") || !strings.Contains(strings.ToLower(errorText), "retired") ||
		!strings.Contains(errorText, "--restore") || f.forwardedRegisters.Load() != 0 {
		t.Fatal("retired implicit access was silently forwarded or minted instead of receiving its recovery hint")
	}
	after, err := readNonceStore(filepath.Join(f.dir, scopedNonceStore))
	if err != nil || len(after) != 2 {
		t.Error("retirement refusal changed the saved cache")
	}
	if strings.Contains(errorText, "fixture-retained-value") {
		t.Error("retirement hint exposed the retained value")
	}
}

func TestRetiredRecoveryNameKeepsOwnScopeAndExplicitPriority(t *testing.T) {
	for _, own := range []bool{false, true} {
		t.Run(fmt.Sprint(own), func(t *testing.T) {
			f := newRecoveryStdio(t)
			project := t.TempDir()
			all := map[string]string{"retired-name:v1:worker": retiredCacheFixtureMarker()}
			args := map[string]any{"name": "worker", "cwd": project}
			if own {
				key := canonicalNonceKey(project, nonceCacheName("worker", "codex-thread:"+f.thread))
				all[key+"\x00choice"] = "fixture-owned-scope"
			} else {
				args["nonce"] = "fixture-explicit-recovery"
			}
			writeNamedRecoveryCache(t, f.dir, scopedNonceStore, all)
			result := recoveryStdioOK(t, f.call("register", args))
			if result["agent_id"] == "" || result["token"] == "" {
				t.Error("retirement overrode own-scope or explicit recovery")
			}
		})
	}
}

func TestDoctorEarlyRecoveryRetirementWarningIsReadOnly(t *testing.T) {
	f := newRecoveryCacheCLI(t)
	t.Setenv("DIBS_DIR", f.dir)
	t.Setenv("HOME", f.dir)
	t.Setenv("USERPROFILE", f.dir)
	path := filepath.Join(f.dir, scopedNonceStore)
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	left := int64(40_000_001) - info.Size()
	padding := []byte(strings.Repeat(" ", 64<<10))
	for left > 0 {
		n, err := file.Write(padding[:min(int64(len(padding)), left)])
		if err != nil {
			t.Fatal(err)
		}
		left -= int64(n)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := captureStdout(t, func() error { return doctor([]string{"--json"}) })
	var report doctorReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, check := range report.Checks {
		if strings.Contains(check.What, "recovery cache") {
			found = check.Level == "warning" && strings.Contains(check.What+check.Fix, "fixture-old") &&
				strings.Contains(check.Fix, "recovery-cache") && strings.Contains(check.Fix, "untracked")
		}
	}
	if !found {
		t.Error("doctor omitted early40MB untracked-scope retirement advice")
	}
	if strings.Contains(out, "fixture-retired-value") || strings.Contains(out, "fixture-owner-value") {
		t.Error("doctor disclosed a credential value")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Error("doctor changed the recovery cache")
	}
}
