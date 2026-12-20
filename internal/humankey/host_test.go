// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package humankey

import (
	"crypto/elliptic"
	"testing"
	"time"
)

func TestHostKeysAreSeparateBoundAndBounded(t *testing.T) {
	dir := t.TempDir()
	s := NewHostStore(dir)
	now := time.Now()
	_, pub := softKey(t, elliptic.P256())
	first, err := s.AddHost(pub, "laptop", 1, now)
	if err != nil {
		t.Fatal(err)
	}
	if retry, err := s.AddHost(pub, "laptop", 1, now); err != nil || retry.ID != first.ID {
		t.Fatalf("retry changed key: %+v %v", retry, err)
	}
	if _, err := s.AddHost(pub, "other", 1, now); err == nil {
		t.Fatal("host stole another host's key")
	}
	for range 7 {
		_, pub := softKey(t, elliptic.P256())
		if _, err := s.AddHost(pub, "laptop", 1, now); err != nil {
			t.Fatal(err)
		}
	}
	_, extra := softKey(t, elliptic.P256())
	if _, err := s.AddHost(extra, "laptop", 1, now); err == nil {
		t.Fatal("unbounded host key enrollment")
	}
	current, err := s.AddHost(extra, "laptop", 2, now)
	if err != nil || current.Authority() == first.Authority() {
		t.Fatalf("new issuance failed: %+v %v", current, err)
	}
	keys, err := s.List()
	if err != nil || len(keys) != 1 {
		t.Fatalf("obsolete host keys were not pruned: %+v %v", keys, err)
	}
	if _, err := s.AddHost(pub, "laptop", 1, now); err == nil {
		t.Fatal("stale issuance restored a key")
	}
	legacy, err := NewStore(dir).List()
	if err != nil || len(legacy) != 0 {
		t.Fatalf("old reader sees automatic keys: %+v %v", legacy, err)
	}
}
