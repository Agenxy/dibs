// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package localtransport

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrivateLockNeverFollowsRepairsOrSubstitutesAnUnsafeObject(t *testing.T) {
	if !Supported() {
		t.Skip("Unix no-follow lock contract")
	}
	for _, kind := range []string{"new", "private", "public", "symlink", "hardlink"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Chmod(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path, outside := filepath.Join(dir, "lock"), filepath.Join(dir, "other")
			if err := os.WriteFile(outside, []byte("unchanged"), 0o600); err != nil {
				t.Fatal(err)
			}
			var err error
			switch kind {
			case "private", "public":
				err = os.WriteFile(path, []byte("unchanged"), 0o600)
			case "symlink":
				err = os.Symlink(outside, path)
			case "hardlink":
				err = os.Link(outside, path)
			}
			if err != nil {
				t.Fatal(err)
			}
			if kind == "public" {
				if err := os.Chmod(path, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			f, err := OpenPrivateLock(path)
			if f != nil {
				_ = f.Close()
			}
			if (err == nil) != (kind == "new" || kind == "private") {
				t.Fatal("wrong lock admission", kind, err)
			}
			body, err := os.ReadFile(outside)
			if err != nil || string(body) != "unchanged" {
				t.Fatal("outside object changed", err)
			}
			if kind == "public" {
				info, err := os.Stat(path)
				if err != nil || info.Mode().Perm() != 0o644 {
					t.Fatal("permissive lock was silently repaired", err)
				}
			}
		})
	}
}
