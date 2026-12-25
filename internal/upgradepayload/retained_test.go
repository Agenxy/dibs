// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package upgradepayload

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/localtransport"
)

func TestRetainedRecordDetectsDamageAndAcceptsLegacyCache(t *testing.T) {
	dir := syntheticPayload(t)
	if err := CheckRecord(dir); err != nil {
		t.Fatal("legacy cache without receipt must remain usable:", err)
	}
	record, err := payloadRecord(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeRecord(dir, record); err != nil {
		t.Fatal(err)
	}
	if err := CheckRecord(dir); err != nil {
		t.Fatal("unchanged copy rejected:", err)
	}
	copied := filepath.Join(t.TempDir(), "copied")
	if err := Copy(dir, copied); err != nil {
		t.Fatal(err)
	}
	if err := CheckCopiedRecord(dir, copied); err != nil {
		t.Fatal("byte-identical staged copy rejected:", err)
	}
	if err := os.WriteFile(filepath.Join(copied, "dibd"), []byte("damaged staged image"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CheckCopiedRecord(dir, copied); err == nil {
		t.Fatal("changed staged payload accepted before paired capture")
	}
	if err := os.WriteFile(filepath.Join(dir, "dibs"), []byte("damaged cached image"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CheckRecord(dir); err == nil || !strings.Contains(err.Error(), "damage record") {
		t.Fatalf("copy-time cache damage undetected: %v", err)
	}
}

func TestRetainedCopyVerificationFailureKeepsOldCacheAndCleansStage(t *testing.T) {
	source := syntheticPayload(t)
	parent := t.TempDir()
	dest := filepath.Join(parent, "last-payload")
	if err := Copy(source, dest); err != nil {
		t.Fatal(err)
	}
	before, err := Digest(filepath.Join(dest, "dibd"))
	if err != nil {
		t.Fatal(err)
	}
	failed := errors.New("fixture rejects newly copied payload")
	if err := replace(source, dest, func(string) error { return failed }); !errors.Is(err, failed) {
		t.Fatalf("verification did not stop cache replacement: %v", err)
	}
	after, err := Digest(filepath.Join(dest, "dibd"))
	if err != nil || before != after {
		t.Fatal("failed retention damaged previous cache:", err)
	}
	entries, err := os.ReadDir(parent)
	if err != nil || len(entries) != 1 || entries[0].Name() != "last-payload" {
		t.Fatalf("failed retention left staging files: %v %v", entries, err)
	}
}

func TestRetainedRecordBoundsAndSpaceRefusal(t *testing.T) {
	dir := syntheticPayload(t)
	if err := os.WriteFile(filepath.Join(dir, damageRecordName), make([]byte, maxRecordBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckRecord(dir); err == nil {
		t.Fatal("oversized damage record accepted")
	}
	if err := CheckSpace(dir, math.MaxUint64); err == nil {
		t.Fatal("impossible staging demand was accepted")
	}
}

func TestUnidentifiedAdmittedBuildCannotMintPreviousSoftware(t *testing.T) {
	for _, version := range []string{"", "devel", "devel+abcdef123456.dirty"} {
		t.Run(version, func(t *testing.T) {
			dir := t.TempDir()
			if version != "" {
				body := []byte("\"" + version + "\"")
				if err := os.WriteFile(filepath.Join(dir, "serving-build.json"), body, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := RetainInstalled(dir, t.TempDir()); err == nil {
				t.Fatal("unidentified previous build accepted")
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) > 1 {
				t.Fatal("refusal initialized board state")
			}
		})
	}
	if !ProvenVersion("devel+abcdef123456") {
		t.Fatal("clean revision-qualified development policy changed")
	}
}

func syntheticPayload(t *testing.T) string {
	t.Helper()
	if !localtransport.Supported() {
		t.Skip("private local upgrade copies are unsupported")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dibs", "dibd"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("synthetic image "+name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
