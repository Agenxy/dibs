// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
)

func TestRollbackPreviewListsOlderPairedCuts(t *testing.T) {
	home := cliIPCProfile(t)
	dir := filepath.Join(home, "board")
	store := boardbackup.UpgradeStore(dir)
	if err := os.MkdirAll(store, 0o700); err != nil {
		t.Fatal(err)
	}
	older, _ := rollbackChoiceFixture(t, store, "cut-01", "0.0.15", "choice-fixture")
	latest, cut := rollbackChoiceFixture(t, store, "cut-02", "0.0.16", "choice-fixture")
	rollbackChoiceFixture(t, store, "cut-03", "foreign-build", "another-board")
	p := &rollbackPreview{
		p: &plan{dir: dir}, cutDir: latest, cut: cut,
		version: "0.0.16", current: cut.Check.Cut,
	}
	out, err := captureStdout(t, func() error { p.report(); return nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"previous build 0.0.16", "0.0.15", rollbackCutArg(older)} {
		if !strings.Contains(out, want) {
			t.Fatalf("rollback preview hides selectable previous writer %q: %s", want, out)
		}
	}
	if strings.Contains(out, "foreign-build") {
		t.Fatal("another board's cut appeared in rollback choices")
	}
}

// This is a receipt/display fixture, not a proof that synthetic software can
// run. The actual rollback command still rechecks the selected old binary.
func rollbackChoiceFixture(t *testing.T, store, name, version, node string) (string, boardbackup.UpgradeCut) {
	t.Helper()
	dir := filepath.Join(store, name)
	if err := os.MkdirAll(filepath.Join(dir, "payload"), 0o700); err != nil {
		t.Fatal(err)
	}
	cut := boardbackup.UpgradeCut{
		Previous: "payload", PreviousVersion: version, PreviousVerified: true,
		Check: boardbackup.UpgradeCheck{Build: "candidate", Cut: boardbackup.Manifest{
			Version: 1, Node: node, Serial: 2, Head: strings.Repeat("a", 64), At: time.Now().UTC(),
		}},
	}
	for _, name := range []string{"dibs", "dibd"} {
		path := filepath.Join(dir, "payload", name)
		if err := os.WriteFile(path, []byte("synthetic "+version+name), 0o700); err != nil {
			t.Fatal(err)
		}
		digest, err := upgradeDigest(path)
		if err != nil {
			t.Fatal(err)
		}
		if name == "dibs" {
			cut.PreviousCLI = digest
		} else {
			cut.PreviousID = digest
		}
	}
	guard := struct {
		State string                 `json:"state"`
		Cut   boardbackup.ReceiptCut `json:"cut"`
	}{"verified", boardbackup.ReceiptCut{Node: node, Serial: 2, Head: cut.Check.Cut.Head, At: cut.Check.Cut.At}}
	for name, value := range map[string]any{"upgrade-cut.json": cut, boardbackup.RestoreMarker: guard} {
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := boardbackup.ReadUpgradeCut(dir); err != nil {
		t.Fatal("setup: cold cut receipt:", err)
	}
	return dir, cut
}
