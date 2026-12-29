// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecoveryCacheCLINoopNamesWhatDidNotChange(t *testing.T) {
	f := newRecoveryCacheCLI(t)
	path := filepath.Join(f.dir, scopedNonceStore)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.run(t, "--retire", "fixture-no-such-name")
	if err != nil || !strings.Contains(string(out), "Nothing retired:") ||
		!strings.Contains(string(out), "fixture-no-such-name") {
		t.Error("zero-row retirement did not name the unchanged selection")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatal("zero-row retirement changed the cache")
	}
	receipt := retireRecoveryCLIFixture(t, f, "fixture-old")
	before, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out, err = f.run(t, "--restore", receipt.Backup, "--name", "fixture-no-such-name")
	if err != nil || !strings.Contains(string(out), "Nothing restored:") ||
		!strings.Contains(string(out), "fixture-no-such-name") {
		t.Error("zero-row restoration did not name the unchanged selection")
	}
	after, err = os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatal("zero-row restoration changed the cache")
	}
}
