// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package localtransport

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestPrivateLogTightensThroughTheOpenedDescriptor(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "existing.log")
	if err := os.WriteFile(path, []byte("history"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := OpenPrivateLog(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("not private")
	}
}

func TestPrivateModeRepairPreservesBytesAndRefusesUntrustedObjects(t *testing.T) {
	for _, kind := range []string{"regular", "symlink", "hardlink", "other-writers"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			path, outside := filepath.Join(dir, "certificate.pem"), filepath.Join(dir, "other.pem")
			const original = "opaque certificate bytes; do not reissue"
			if err := os.WriteFile(outside, []byte(original), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(outside, 0o644); err != nil {
				t.Fatal(err)
			}
			var setup error
			switch kind {
			case "regular", "other-writers":
				setup = os.WriteFile(path, []byte(original), 0o644)
			case "symlink":
				setup = os.Symlink(outside, path)
			case "hardlink":
				setup = os.Link(outside, path)
			}
			if setup != nil {
				t.Fatal(setup)
			}
			if kind == "other-writers" {
				if err := os.Chmod(path, 0o666); err != nil {
					t.Fatal(err)
				}
			}
			err := TightenPrivateFile(path)
			if (err == nil) != (kind == "regular") {
				t.Fatal("wrong repair decision", err)
			}
			contents, readErr := os.ReadFile(outside)
			if readErr != nil || !bytes.Equal(contents, []byte(original)) {
				t.Fatal("external object changed")
			}
			info, statErr := os.Stat(outside)
			if statErr != nil || info.Mode().Perm() != 0o644 {
				t.Fatal("external mode changed")
			}
			if kind == "regular" {
				info, statErr := os.Stat(path)
				contents, readErr := os.ReadFile(path)
				if statErr != nil || info.Mode().Perm() != 0o600 || readErr != nil || string(contents) != original {
					t.Fatal("mode repair changed bytes or failed to tighten")
				}
			}
		})
	}
}
