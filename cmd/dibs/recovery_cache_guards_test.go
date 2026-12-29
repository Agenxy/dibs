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

func TestRecoveryCacheDocumentRejectsEveryNonStringAndDuplicate(t *testing.T) {
	for _, raw := range []string{
		`null`, `[]`, `{"a":null}`, `{"a":4}`, `{"a":{}}`,
		`{"a":"one","a":"two"}`, `{"a":"one"} {}`, `{"a":"one"`,
	} {
		t.Run(raw, func(t *testing.T) {
			if err := walkRecoveryDocument(strings.NewReader(raw), func(string, string) {}); err == nil {
				t.Error("damaged recovery document was accepted as replacement authority")
			}
		})
	}
}

func TestRecoveryCacheRowsProtectEmptyUseAndUnknownCopies(t *testing.T) {
	project := t.TempDir()
	scope := fmt.Sprintf("session:v1:%064x:fixture-protected", 100)
	key := canonicalNonceKey(project, scope)
	rows := map[string]string{key + "\x00choice": "fixture-private", nonceScopePrefix + scope: ""}
	if remove, _ := recoveryRetirementRows(rows, "fixture-protected"); len(remove) != 0 {
		t.Fatal("an empty use record did not protect its scope")
	}
	delete(rows, nonceScopePrefix+scope)
	rows[key+"\x00future-shape"] = "fixture-private"
	rows[key+"\x00"+strings.Repeat("1", 64)] = "fixture-private"
	remove, scopes := recoveryRetirementRows(rows, "fixture-protected")
	if len(remove) != 1 || !remove[key+"\x00choice"] || len(scopes) != 1 {
		t.Error("unknown or mismatched-digest rows were treated as disposable")
	}
}

func TestRecoveryCacheCLIRefusesDamagedDocumentsWithoutCopy(t *testing.T) {
	f := newRecoveryCacheCLI(t)
	path := filepath.Join(f.dir, scopedNonceStore)
	for _, raw := range []string{`{"unknown":null}`, `{"unknown":"one","unknown":"two"}`, `{"broken":`} {
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := f.run(t, "--retire", "fixture-old", "--json")
		if err == nil {
			t.Errorf("damaged input accepted: %s", out)
		}
		after, err := os.ReadFile(path)
		if err != nil || string(after) != raw {
			t.Fatal("damaged cache changed")
		}
		copies, err := filepath.Glob(filepath.Join(f.dir, recoveryCacheBackupPrefix+"*"))
		if err != nil || len(copies) != 0 {
			t.Fatal("refusal created a recovery copy despite unreadable source")
		}
	}
}

func TestRecoveryCacheCLIIdentityRefusalSurvivesOfflineOverride(t *testing.T) {
	f := newRecoveryCacheCLI(t)
	path := filepath.Join(f.dir, scopedNonceStore)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, "node_id"), []byte("different-board"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := f.run(t, "--retire", "fixture-old", "--allow-board-unavailable", "--json")
	if err == nil || !strings.Contains(string(out), "does not match") {
		t.Fatal("known wrong board identity was overridden")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatal("identity refusal modified access")
	}
}

func TestRecoveryCacheCLIRestoreRefusesLinkedCopies(t *testing.T) {
	f := newRecoveryCacheCLI(t)
	out, err := f.run(t, "--retire", "fixture-old", "--json")
	if err != nil {
		t.Fatalf("fixture retirement: %v: %s", err, out)
	}
	var receipt recoveryCacheReceipt
	if err := json.Unmarshal(out, &receipt); err != nil || receipt.Backup == "" {
		t.Fatal("missing retirement receipt")
	}
	path := filepath.Join(f.dir, scopedNonceStore)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"symbolic", "hard"} {
		link := filepath.Join(f.dir, recoveryCacheBackupPrefix+kind+".json")
		if kind == "symbolic" {
			err = os.Symlink(receipt.Backup, link)
		} else {
			err = os.Link(receipt.Backup, link)
		}
		if err != nil {
			t.Fatal(err)
		}
		if out, err := f.run(t, "--restore", link, "--name", "fixture-old", "--json"); err == nil {
			t.Fatalf("linked private copy accepted: %s", out)
		}
		after, err := os.ReadFile(path)
		if err != nil || string(after) != string(before) {
			t.Fatal("linked-copy refusal modified access")
		}
	}
}
