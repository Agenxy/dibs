// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package testexec

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestScratchReclaimsOldParentWithFixtureDenyACL(t *testing.T) {
	base := t.TempDir()
	parent := filepath.Join(base, scratchPrefix+"1234")
	dir := filepath.Join(parent, "deny-delete-5678")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/bin/chmod", "+a", "everyone deny delete", dir).CombinedOutput(); err != nil {
		t.Fatalf("install fixture ACL: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("/bin/chmod", "-a", "everyone deny delete", dir).Run() })
	old := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(parent, old, old); err != nil {
		t.Fatal(err)
	}
	s, err := NewScratch(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(parent); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old ACL fixture prevented reclamation of its parent: %v", err)
	}
}

func TestScratchCreatesFreshParentWhenStaleParentCannotBeRemoved(t *testing.T) {
	base := t.TempDir()
	stale := filepath.Join(base, scratchPrefix+"12345")
	if err := os.Mkdir(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/bin/chmod", "+a", "everyone deny delete", stale).CombinedOutput(); err != nil {
		t.Fatalf("install fixture ACL: %v: %s", err, out)
	}
	t.Cleanup(func() {
		if out, err := exec.Command("/bin/chmod", "-a", "everyone deny delete", stale).CombinedOutput(); err != nil {
			t.Errorf("restore fixture ACL: %v: %s", err, out)
		}
	})
	old := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}

	scratch, err := NewScratch(base)
	if err != nil {
		t.Fatalf("create a new test parent with an undeletable stale parent: %v", err)
	}
	if err := scratch.Close(); err != nil {
		t.Fatalf("remove the current test parent: %v", err)
	}
	if _, err := os.Lstat(stale); err != nil {
		t.Fatalf("stale parent with deny-delete ACL should still exist: %v", err)
	}
	if _, err := os.Lstat(scratch.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("current test parent should be gone: %v", err)
	}
}
