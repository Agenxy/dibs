// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNonceWriteRecoveryRunsUnderWriterLock(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, nonceStore)
	if err := os.WriteFile(legacy, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	lock, err := lockScopedNonceStore(legacy)
	if err != nil {
		t.Fatal(err)
	}
	active, err := createNonceTemp(dir, false)
	if err != nil {
		lock()
		t.Fatal(err)
	}
	if next, err := lockScopedNonceStore(legacy); err == nil {
		next()
		_ = active.Close()
		lock()
		t.Fatal("another writer acquired the live transaction's lock")
	}
	if _, err := os.Stat(active.Name()); err != nil {
		t.Fatalf("recovery removed an active temporary: %v", err)
	}
	_ = active.Close()
	lock() // simulate process exit before the rename or deferred cleanup
	next, err := lockScopedNonceStore(legacy)
	if err != nil {
		t.Fatal(err)
	}
	defer next()
	if _, err := os.Stat(active.Name()); !os.IsNotExist(err) {
		t.Fatalf("next transaction kept the interrupted temporary: %v", err)
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatalf("recovery touched the authoritative cache: %v", err)
	}
}

func TestAgedLegacyNonceSweepLeavesLiveAndForeignNames(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	for _, name := range []string{".nonces-123", ".nonces-456", ".nonces-other", nonceStore + ".lock"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := filepath.Join(dir, ".nonces-123")
	if err := os.Chtimes(old, now.Add(-72*time.Hour), now.Add(-72*time.Hour)); err != nil {
		t.Fatal(err)
	}
	removeAbandonedNonceWrites(dir, now)
	if _, err := os.Stat(old); err != nil {
		t.Fatal("old writer lock did not protect its temporary")
	}
	if err := os.Remove(filepath.Join(dir, nonceStore+".lock")); err != nil {
		t.Fatal(err)
	}
	removeAbandonedNonceWrites(dir, now)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("aged abandoned temporary was not swept")
	}
	for _, name := range []string{".nonces-456", ".nonces-other"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("sweep should leave %s: %v", name, err)
		}
	}
}

func TestNonceWriteRecoveryUnlinksOddPendingEntries(t *testing.T) {
	dir := t.TempDir()
	cache := filepath.Join(dir, nonceStore)
	if err := os.WriteFile(cache, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cache, filepath.Join(dir, scopedNoncePending)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, legacyNoncePending), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	unlock, err := lockScopedNonceStore(cache)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	for _, pending := range []string{scopedNoncePending, legacyNoncePending} {
		if _, err := os.Lstat(filepath.Join(dir, pending)); !os.IsNotExist(err) {
			t.Fatalf("unexpected pending entry after recovery: %v", err)
		}
	}
	if data, err := os.ReadFile(cache); err != nil || string(data) != "{}" {
		t.Fatal("recovery touched the authoritative credential file")
	}
}
