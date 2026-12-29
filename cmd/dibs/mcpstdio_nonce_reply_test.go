// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/agenxy/dibs/internal/paths"
)

func TestStdioRegistrationReportsUnsavedRecovery(t *testing.T) {
	for _, tc := range []struct{ source, fault string }{
		{"supplied", "busy lock"},
		{"pinned", "oversize"},
		{"supplied", "damaged"},
		{"supplied", "write refused"},
		{"automatic", "busy lock"},
		{"automatic", "damaged"},
		{"remembered", "damaged"},
		{"candidate list", "damaged"},
		{"supplied", ""},
		{"automatic", ""},
	} {
		label := tc.source + "/" + tc.fault
		if tc.fault == "" {
			label += "saved"
		}
		t.Run(label, func(t *testing.T) {
			testStdioRegistrationSave(t, tc.source, tc.fault)
		})
	}
}

func testStdioRegistrationSave(t *testing.T, source, fault string) {
	t.Helper()
	t.Setenv("DIBS_TEST_NONCE_SAVE_LIMITS", "1")
	const recovery = "synthetic-registration-recovery-fixture"
	project := t.TempDir()
	args := map[string]any{"name": "save-worker", "cwd": project}
	var pin string
	switch source {
	case "pinned":
		pin = recovery
	case "supplied":
		args["nonce"] = recovery
	}
	f := newRecoveryStdioWithPin(t, pin)
	store := filepath.Join(f.dir, scopedNonceStore)
	if source == "remembered" {
		name := nonceCacheName("save-worker", "codex-thread:"+f.thread)
		writeNamedRecoveryCache(t, f.dir, scopedNonceStore, map[string]string{
			canonicalNonceKey(project, name): recovery,
		})
	}
	if source == "candidate list" {
		recoveryStdioOK(t, f.call("register", map[string]any{"name": "save-worker", "nonce": recovery, "cwd": project}))
		args["recovery_nonces"] = []string{"synthetic-unselected-candidate", recovery}
	}
	forwarded := f.forwardedRegisters.Load()
	var injected atomic.Bool
	if fault != "" {
		// Fault after preflight and before the real daemon replies, so a
		// refused preflight can't stand in for an accepted registration.
		before := func() { injected.Store(failRegistrationSave(t, f.dir, store, fault)) }
		f.beforeRegister.Store(&before)
	}
	got := recoveryStdioOK(t, f.call("register", args))
	if got["agent_id"] == nil || got["token"] == nil || f.forwardedRegisters.Load() != forwarded+1 {
		t.Fatal("setup: register did not return the real board's seat and token")
	}
	note, _ := got["recovery_cache_note"].(string)
	if fault == "" {
		if note != "" || got["nonce"] != nil {
			t.Fatal("normal registration added recovery advice or exposed the nonce")
		}
		cache, err := readNonceStore(store)
		if err != nil || rememberedRecoveryCandidate(cache, project, f.thread) == "" {
			t.Fatalf("normal registration did not save its scoped recovery entry: %v", err)
		}
		return
	}
	if !injected.Load() {
		t.Fatal("setup: save fault was not installed")
	}
	if !strings.Contains(note, "could not save") || !strings.Contains(note, "nonce") ||
		strings.Contains(note, recovery) || strings.Contains(note, f.dir) {
		t.Error("successful registration did not explain the failed recovery save")
	}
	nonce := recovery
	if source == "automatic" || source == "remembered" {
		nonce, _ = got["nonce"].(string)
		if nonce == "" || strings.Contains(note, nonce) || source == "remembered" && nonce != recovery {
			t.Error("legacy bridge did not return the selected credential privately beside its note")
		}
	} else if got["nonce"] != nil {
		t.Error("the reply repeated a supplied or pinned recovery secret")
	}
	if source == "candidate list" &&
		(got["recovery_nonce_index"] != float64(1) || !strings.Contains(note, "recovery_nonce_index")) {
		t.Error("the reply lost the board's selected candidate or failed to explain how to reuse it")
	}
	if fault == "write refused" {
		blocked := filepath.Join(f.dir, scopedNoncePending)
		if err := os.Remove(blocked); err != nil {
			t.Fatal("remove fixture obstruction:", err)
		}
		retried := recoveryStdioOK(t, f.call("register", args))
		if retried["agent_id"] != got["agent_id"] || retried["recovery_cache_note"] != nil {
			t.Error("same nonce did not recover the seat cleanly after fixing the cache")
		}
		cache, err := readNonceStore(store)
		if err != nil || rememberedRecoveryCandidate(cache, project, f.thread) != recovery {
			t.Errorf("corrective retry did not save the recovery entry: %v", err)
		}
	}
	if nonce != "" && strings.Contains(f.stopAndReadStderr(), nonce) {
		t.Error("the bridge logged a recovery credential")
	}
	if nonce != "" {
		recovered := recoveryStdioOK(t, f.direct(t, "register", map[string]any{
			"name": "save-worker", "cwd": project, "nonce": nonce,
		}))
		if recovered["agent_id"] != got["agent_id"] {
			t.Error("the recovery value did not return to the registered seat")
		}
	}
}

func rememberedRecoveryCandidate(cache map[string]string, project, thread string) string {
	values := nonceCandidatesIn(cache, project, nonceCacheName("save-worker", "codex-thread:"+thread))
	if len(values) != 1 {
		return ""
	}
	return values[0]
}

func TestStdioExplicitCustodyReportsUnsavedToken(t *testing.T) {
	f, parent := newCustodyFixture(t, "2.1.353")
	var injected atomic.Bool
	before := func() {
		injected.Store(failRegistrationSave(t, f.dir, filepath.Join(f.dir, scopedNonceStore), "write refused"))
	}
	f.beforeRegister.Store(&before)
	got := recoveryStdioOK(t, custodyFixtureCall(t, f, "register", map[string]any{
		"name": "separate-recovery", "nonce": "fixture-separate-nonce", "cwd": t.TempDir(),
	}))
	if !injected.Load() || got["agent_id"] == parent || got["agent_id"] == nil {
		t.Fatal("setup: the daemon did not register the separate mailbox")
	}
	note, _ := got["recovery_cache_note"].(string)
	if !strings.Contains(note, "could not remember this separate mailbox's token") {
		t.Error("the successful explicit reply hid the failed token save")
	}
	if got["nonce"] != nil || strings.Contains(note, "fixture-separate-nonce") || strings.Contains(note, f.dir) {
		t.Error("the explicit save failure echoed a secret or private path")
	}
}

func failRegistrationSave(t *testing.T, dir, store, fault string) bool {
	t.Helper()
	switch fault {
	case "busy lock":
		file, err := os.OpenFile(filepath.Join(dir, nonceStore)+".scope.lock", os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Error("setup: open recovery lock:", err)
			return false
		}
		if err := paths.LockExclusive(file, false); err != nil {
			_ = file.Close()
			t.Error("setup: hold recovery lock:", err)
			return false
		}
		t.Cleanup(func() { _ = paths.UnlockAndClose(file) })
		return true
	case "oversize":
		body, err := json.Marshal(map[string]string{"old-entry": strings.Repeat("x", 4096)})
		if err != nil {
			t.Error("setup: encode oversized recovery file:", err)
			return false
		}
		return writeRegistrationSaveFault(t, store, body)
	case "damaged":
		return writeRegistrationSaveFault(t, store, []byte("{"))
	case "write refused":
		if err := os.Mkdir(filepath.Join(dir, scopedNoncePending), 0o700); err != nil {
			t.Error("setup: block recovery write:", err)
			return false
		}
		return true
	default:
		t.Error("setup: unknown recovery save fault")
		return false
	}
}

func writeRegistrationSaveFault(t *testing.T, path string, body []byte) bool {
	t.Helper()
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Error("setup: write recovery save fault:", err)
		return false
	}
	return true
}
