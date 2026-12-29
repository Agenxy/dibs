// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/procexec"
)

type recoveryCacheCLI struct {
	dir, binary    string
	server         *localTestServer
	rows           map[string]string
	scope, project string
	queries        atomic.Int64
	open           atomic.Int64
}

func newRecoveryCacheCLI(t *testing.T) *recoveryCacheCLI {
	t.Helper()
	f := &recoveryCacheCLI{dir: cliIPCProfile(t), binary: filepath.Join(t.TempDir(), "dibs"), project: t.TempDir()}
	buildCLIFixture(t, f.binary, ".")
	f.rows = map[string]string{"unknown-fixture": "fixture-unknown-value", "credential:v1:fixture": `{"nonce":"fixture-managed-value"}`}
	for i, value := range []string{"fixture-retired-value", "fixture-owner-value", "fixture-use-value"} {
		scope := fmt.Sprintf("session:v1:%064x:fixture-old", i+1)
		key := canonicalNonceKey(f.project, scope)
		f.rows[key+"\x00choice"], f.rows[key+"\x00"+fmtNonceDigest(value)] = value, value
		if i == 0 {
			f.scope = scope
		}
		if i == 1 {
			f.rows[scopedNonceOwnerPrefix+canonicalNonceKey(f.project, "fixture-old")] = scope
		}
		if i == 2 {
			f.rows[nonceScopePrefix+scope] = "{damaged-use-record"
		}
	}
	other := canonicalNonceKey(f.project, fmt.Sprintf("session:v1:%064x:fixture-old-extra", 11))
	f.rows[other+"\x00choice"] = "fixture-other-name-value"
	writeNamedRecoveryCache(t, f.dir, scopedNonceStore, f.rows)
	if err := os.WriteFile(filepath.Join(f.dir, "local.secret"), []byte(strings.Repeat("a", 64)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, "node_id"), []byte("fixture-board\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	server := newLocalTestServer(t, f.dir, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/recovery-cache-status" {
			http.NotFound(w, r)
			return
		}
		f.queries.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"node": "fixture-board", "name": r.URL.Query().Get("name"),
			"open_seats": f.open.Load(), "closed_seats": 1, "older_bridges": nil,
		})
	}))
	f.server = server
	config := "addr = " + fmt.Sprintf("%q", strings.TrimPrefix(server.URL, "http://")) + "\n"
	if err := os.WriteFile(filepath.Join(f.dir, "dibs.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *recoveryCacheCLI) run(t *testing.T, args ...string) ([]byte, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := procexec.Command(ctx, f.binary, append([]string{"recovery-cache"}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + f.dir, "USERPROFILE=" + f.dir, "DIBS_DIR=" + f.dir, "DIBS_ADMIN=1", "DIBS_NOTIFY=off"}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err != nil {
		return append(stdout.Bytes(), stderr.Bytes()...), err
	}
	return stdout.Bytes(), nil
}

func TestRecoveryCacheCLIReportIsCountsOnlyAndReadOnly(t *testing.T) {
	f := newRecoveryCacheCLI(t)
	path := filepath.Join(f.dir, scopedNonceStore)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.run(t, "--json")
	if err != nil {
		t.Fatalf("recovery-cache count report is unavailable: %v: %s", err, out)
	}
	var report struct {
		Bytes int64 `json:"bytes"`
		Limit int   `json:"limit"`
		Names []struct {
			Name    string `json:"name"`
			Scopes  int    `json:"scopes"`
			WithUse int    `json:"with_use_record"`
			Values  int    `json:"distinct_values"`
		} `json:"names"`
	}
	if err := json.Unmarshal(out, &report); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range report.Names {
		if row.Name == "fixture-old" {
			found = row.Scopes == 3 && row.WithUse == 1 && row.Values == 3
		}
	}
	if !found || report.Bytes != int64(len(before)) || report.Limit != scopedNonceWriteBudget {
		t.Error("report omitted exact scope/use/value counts or byte limits")
	}
	for _, secret := range []string{"fixture-retired-value", "fixture-owner-value", "fixture-use-value", "fixture-managed-value", "fixture-unknown-value"} {
		if bytes.Contains(out, []byte(secret)) {
			t.Error("count report exposed a synthetic credential value")
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Error("count report changed cache bytes")
	}
}

func TestRecoveryCacheCLIRetiresOnlyUntrackedUnownedExactName(t *testing.T) {
	f := newRecoveryCacheCLI(t)
	path := filepath.Join(f.dir, scopedNonceStore)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.run(t, "--retire", "fixture-old", "--json")
	if err != nil {
		t.Fatalf("explicit scoped retirement is unavailable: %v: %s", err, out)
	}
	var receipt struct {
		Backup        string `json:"backup"`
		RemovedScopes int    `json:"removed_scopes"`
		RemovedRows   int    `json:"removed_rows"`
		Restore       string `json:"restore_command"`
		Original      string `json:"original_sha256"`
		Caveat        string `json:"older_bridge_warning"`
	}
	if err := json.Unmarshal(out, &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.RemovedScopes != 1 || receipt.RemovedRows != 2 || receipt.Backup == "" || !strings.Contains(receipt.Restore, "--restore") || !strings.Contains(receipt.Caveat, "second seat") {
		t.Error("retirement receipt omitted narrow effect, recovery command or old-reader gap")
	}
	backup, err := os.ReadFile(receipt.Backup)
	if err != nil || !bytes.Equal(backup, before) {
		t.Fatal("checked recovery copy did not preserve the original bytes")
	}
	if receipt.Original != fmt.Sprintf("%x", sha256.Sum256(before)) {
		t.Error("original content hash is wrong")
	}
	info, err := os.Stat(receipt.Backup)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Error("recovery copy is not private0600")
	}
	after, err := readNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	removed := canonicalNonceKey(f.project, f.scope)
	for key, value := range f.rows {
		if strings.HasPrefix(key, removed+"\x00") {
			if _, exists := after[key]; exists {
				t.Error("selected untracked scope remains")
			}
			continue
		}
		if after[key] != value {
			t.Error("retirement changed a protected, tracked, other-name or unknown row")
		}
	}
	anchor := "retained-nonce:v1:" + fmtNonceDigest("fixture-retired-value")
	if after[anchor] != "fixture-retired-value" || len(nonceCandidatesIn(after, f.project, f.scope)) != 0 {
		t.Error("retired value was lost or lent to automatic lookup")
	}
	if f.queries.Load() < 1 {
		t.Error("retirement did not ask the board at execution")
	}
	for _, value := range f.rows {
		if strings.Contains(string(out), value) {
			t.Error("retirement receipt exposed a private value")
		}
	}
}

func TestRecoveryCacheCLIOpenSeatIsNotAnOfflineOverride(t *testing.T) {
	f := newRecoveryCacheCLI(t)
	f.open.Store(1)
	path := filepath.Join(f.dir, scopedNonceStore)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.run(t, "--retire", "fixture-old", "--allow-board-unavailable", "--json")
	if err == nil || !strings.Contains(string(out), "open seat") {
		t.Error("known-open seat did not refuse retirement with its exact guard")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Error("open-seat refusal changed credentials")
	}
}

func TestRecoveryCacheCLIRestoreAddsMissingAndRefusesDifferences(t *testing.T) {
	f := newRecoveryCacheCLI(t)
	path := filepath.Join(f.dir, scopedNonceStore)
	out, err := f.run(t, "--retire", "fixture-old", "--json")
	if err != nil {
		t.Fatalf("retirement needed for undo proof is unavailable: %v: %s", err, out)
	}
	var receipt struct {
		Backup string `json:"backup"`
	}
	if err := json.Unmarshal(out, &receipt); err != nil || receipt.Backup == "" {
		t.Fatal("no successful retirement recovery copy")
	}
	current, err := readNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	current["new-fixture-after-retirement"] = "fixture-new-saved-access"
	writeNamedRecoveryCache(t, f.dir, scopedNonceStore, current)
	if out, err := f.run(t, "--restore", receipt.Backup, "--name", "fixture-old", "--json"); err != nil {
		t.Fatalf("additive restore failed: %v: %s", err, out)
	}
	restored, err := readNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range f.rows {
		if restored[key] != value {
			t.Error("additive restore lost an original row")
		}
	}
	for key, value := range current {
		if restored[key] != value {
			t.Error("restore lost an intervening saved row or marker")
		}
	}
	// A later accepted selection is not overwritten by historical undo.
	key := canonicalNonceKey(f.project, f.scope) + "\x00choice"
	restored[key] = "fixture-current-different-choice"
	writeNamedRecoveryCache(t, f.dir, scopedNonceStore, restored)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out, err = f.run(t, "--restore", receipt.Backup, "--name", "fixture-old", "--json")
	if err == nil || !strings.Contains(string(out), "different value") {
		t.Error("conflicting restore did not refuse instead of overwriting a later value")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Error("refused restore changed current credentials")
	}
	if _, err := os.Stat(receipt.Backup); err != nil {
		t.Error("undo copy was deleted")
	}
}

func TestRecoveryCacheCLIOfflineOverrideMustBeExplicit(t *testing.T) {
	f := newRecoveryCacheCLI(t)
	f.server.Close()
	path := filepath.Join(f.dir, scopedNonceStore)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.run(t, "--retire", "fixture-old", "--json")
	if err == nil || !strings.Contains(string(out), "cannot ask") {
		t.Error("unavailable board did not refuse the default retirement")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Error("default unavailable-board refusal changed the file")
	}
	out, err = f.run(t, "--retire", "fixture-old", "--allow-board-unavailable", "--json")
	if err != nil {
		t.Fatalf("explicit unavailable-board override failed: %v: %s", err, out)
	}
	var receipt struct {
		Unavailable bool `json:"board_unavailable"`
		Removed     int  `json:"removed_scopes"`
	}
	if err := json.Unmarshal(out, &receipt); err != nil || !receipt.Unavailable || receipt.Removed != 1 {
		t.Error("offline receipt hid the explicit unknown-board choice")
	}
}
