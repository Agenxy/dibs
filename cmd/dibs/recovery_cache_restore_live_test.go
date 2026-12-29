// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func retireRecoveryCLIFixture(t *testing.T, f *recoveryCacheCLI, name string) recoveryCacheReceipt {
	t.Helper()
	out, err := f.run(t, "--retire", name, "--json")
	if err != nil {
		t.Fatalf("fixture retirement: %v: %s", err, out)
	}
	var receipt recoveryCacheReceipt
	if err := json.Unmarshal(out, &receipt); err != nil || receipt.Backup == "" {
		t.Fatal("fixture retirement did not provide a recovery copy")
	}
	return receipt
}

func TestRecoveryCacheRestoreKeepsChangingSweepAndOtherUse(t *testing.T) {
	f := newRecoveryCacheCLI(t)
	use := nonceScopePrefix + fmt.Sprintf("session:v1:%064x:fixture-other", 500)
	f.rows[nonceScopeLastSweep], f.rows[use] = "100", `{"kind":"future-use","last_used":100}`
	writeNamedRecoveryCache(t, f.dir, scopedNonceStore, f.rows)
	receipt := retireRecoveryCLIFixture(t, f, "fixture-old")
	path := filepath.Join(f.dir, scopedNonceStore)
	current, err := readNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	current[nonceScopeLastSweep], current[use] = "200", `{"kind":"future-use","last_used":200}`
	writeNamedRecoveryCache(t, f.dir, scopedNonceStore, current)
	if out, err := f.run(t, "--restore", receipt.Backup, "--name", "fixture-old", "--json"); err != nil {
		t.Fatalf("normal sweep/use updates blocked selected-name undo: %v: %s", err, out)
	}
	after, err := readNonceStore(path)
	if err != nil || after[nonceScopeLastSweep] != current[nonceScopeLastSweep] || after[use] != current[use] {
		t.Fatal("undo overwrote changing sweep/use rows")
	}
	key := canonicalNonceKey(f.project, f.scope) + "\x00choice"
	if after[key] != f.rows[key] {
		t.Fatal("selected retirement row did not return")
	}
}

func TestRecoveryCacheRestoreDoesNotResurrectOtherNames(t *testing.T) {
	f := newRecoveryCacheCLI(t)
	receipt := retireRecoveryCLIFixture(t, f, "fixture-old")
	path := filepath.Join(f.dir, scopedNonceStore)
	current, err := readNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	other := canonicalNonceKey(f.project, fmt.Sprintf("session:v1:%064x:fixture-old-extra", 11)) + "\x00choice"
	if current[other] == "" {
		t.Fatal("fixture did not seed the unrelated name")
	}
	delete(current, other)
	writeNamedRecoveryCache(t, f.dir, scopedNonceStore, current)
	if out, err := f.run(t, "--restore", receipt.Backup, "--name", "fixture-old", "--json"); err != nil {
		t.Fatalf("selected-name restore: %v: %s", err, out)
	}
	after, err := readNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := after[other]; exists {
		t.Error("undo resurrected a housekeeping-deleted row of another name")
	}
}

func TestRecoveryCacheRestoreAfterActualRegistrationAndDueSweep(t *testing.T) {
	f := newRecoveryStdio(t)
	enableRecoveryCacheStatus(t, f)
	project := t.TempDir()
	const otherValue = "synthetic-other-live-credential"
	args := map[string]any{"name": "fixture-other-live", "cwd": project, "nonce": otherValue}
	registered := recoveryStdioOK(t, f.direct(t, "register", args))
	if registered["agent_id"] == nil || registered["token"] == nil {
		t.Fatal("real board did not establish the unrelated seat")
	}
	old := time.Now().Add(-nonceScopeSweepEvery - time.Hour)
	scope := nonceCacheName("fixture-other-live", "codex-thread:"+f.thread)
	retired := nonceCacheName("fixture-retired", "codex-thread:retired-fixture")
	expired := nonceCacheName("fixture-expired", "codex-thread:expired-fixture")
	expiredKey := canonicalNonceKey(project, expired) + "\x00choice"
	rows := map[string]string{
		canonicalNonceKey(project, scope) + "\x00choice":   otherValue,
		canonicalNonceKey(project, retired) + "\x00choice": "synthetic-retired-value",
		expiredKey:           "synthetic-expired-value",
		nonceScopeLastSweep:  strconv.FormatInt(old.Unix(), 10),
		nonceScopeFirstSweep: strconv.FormatInt(time.Now().Add(-2*nonceScopeRetention).Unix(), 10),
	}
	noteNonceScopeUse(rows, scope, "codex-thread:"+f.thread, old)
	noteNonceScopeUse(rows, expired, "codex-thread:expired-fixture", time.Now().Add(-2*nonceScopeRetention))
	writeNamedRecoveryCache(t, f.dir, scopedNonceStore, rows)
	cli := &recoveryCacheCLI{dir: f.dir, binary: filepath.Join(t.TempDir(), "dibs")}
	buildCLIFixture(t, cli.binary, ".")
	receipt := retireRecoveryCLIFixture(t, cli, "fixture-retired")
	reply := recoveryStdioOK(t, f.call("register", args))
	if reply["agent_id"] != registered["agent_id"] {
		t.Fatal("unrelated real registration moved to another seat")
	}
	recoveryStdioOK(t, f.call("check_in", map[string]any{"token": reply["token"]}))
	path := filepath.Join(f.dir, scopedNonceStore)
	current, err := readNonceStore(path)
	if err != nil || current[nonceScopeLastSweep] == rows[nonceScopeLastSweep] ||
		current[nonceScopePrefix+scope] == rows[nonceScopePrefix+scope] {
		t.Fatal("fixture did not actually refresh sweep and use records")
	}
	if _, exists := current[expiredKey]; exists {
		t.Fatal("real housekeeping did not remove the expired unrelated scope")
	}
	if out, err := cli.run(t, "--restore", receipt.Backup, "--name", "fixture-retired", "--json"); err != nil {
		t.Fatalf("actual registration housekeeping blocked selected-name undo: %v: %s", err, out)
	}
	after, err := readNonceStore(path)
	if err != nil || after[nonceScopeLastSweep] != current[nonceScopeLastSweep] ||
		after[nonceScopePrefix+scope] != current[nonceScopePrefix+scope] {
		t.Fatal("undo overwrote real housekeeping state")
	}
	if _, exists := after[expiredKey]; exists {
		t.Error("undo resurrected a real housekeeping-deleted unrelated credential")
	}
	if after[canonicalNonceKey(project, retired)+"\x00choice"] != "synthetic-retired-value" {
		t.Error("undo did not restore the selected removed row")
	}
	if _, err := os.Stat(receipt.Backup); err != nil {
		t.Fatal("permanent private copy disappeared")
	}
}

func TestRecoveryCacheRestoreRequiresExactNameAndChecksKnownCopy(t *testing.T) {
	f := newRecoveryCacheCLI(t)
	receipt := retireRecoveryCLIFixture(t, f, "fixture-old")
	if !strings.Contains(receipt.RestoreCommand, "--name "+shellArg("fixture-old")) {
		t.Fatal("printed recovery command omitted the exact retired name")
	}
	path := filepath.Join(f.dir, scopedNonceStore)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.run(t, "--restore", receipt.Backup, "--json"); err == nil {
		t.Fatal("restore guessed a name instead of requiring it")
	}
	out, err := f.run(t, "--restore", receipt.Backup, "--name", "fixture-old", "--json")
	if err != nil {
		t.Fatalf("known-copy restore: %v: %s", err, out)
	}
	var restored recoveryCacheReceipt
	if err := json.Unmarshal(out, &restored); err != nil || restored.CopyIdentity != "marker-verified" ||
		restored.CopySHA256 != receipt.OriginalSHA256 {
		t.Fatal("restore omitted known-marker hash verification")
	}
	// Return to the selected retired state without modifying the real copy.
	if err := os.WriteFile(path, before, 0o600); err != nil {
		t.Fatal(err)
	}
	copyRows, err := readNonceStore(receipt.Backup)
	if err != nil {
		t.Fatal(err)
	}
	copyRows["unknown-fixture"] = "fixture-changed-copy"
	writeNamedRecoveryCache(t, f.dir, filepath.Base(receipt.Backup), copyRows)
	out, err = f.run(t, "--restore", receipt.Backup, "--name", "fixture-old", "--json")
	if err == nil || !strings.Contains(string(out), "hash differs") {
		t.Fatal("a modified marker-known private copy was accepted")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatal("copy-hash refusal changed current access")
	}
}

func TestRecoveryCacheRestoreDisclosesUnrecordedCopyIdentity(t *testing.T) {
	f := newRecoveryCacheCLI(t)
	receipt := retireRecoveryCLIFixture(t, f, "fixture-old")
	raw, err := os.ReadFile(receipt.Backup)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(f.dir, recoveryCacheBackupPrefix+"later-fixture.json")
	if err := os.WriteFile(other, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := f.run(t, "--restore", other, "--name", "fixture-old", "--json")
	if err != nil {
		t.Fatalf("explicit unrecorded-copy restore: %v: %s", err, out)
	}
	var restored recoveryCacheReceipt
	if err := json.Unmarshal(out, &restored); err != nil || restored.CopyIdentity != "not-recorded" ||
		restored.CopySHA256 != receipt.OriginalSHA256 || restored.AddedRows != receipt.RemovedRows {
		t.Fatal("receipt silently treated an unrecorded copy as marker-verified")
	}
}
