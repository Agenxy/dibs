// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestForwardTrustRequiresBoardCAAndServiceName(t *testing.T) {
	const joinName = "dibs-join.invalid"
	t.Run("unrelated leaf", func(t *testing.T) {
		dir := t.TempDir()
		leaf, ca := issuedChain(t, true, joinName)
		if _, err := trustPinned(dir, serveChain(t, leaf), keyPin(ca)); err == nil {
			t.Fatal("accepted a join service leaf outside the pinned chain")
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			t.Fatalf("unexpected trust record after refusal: %v, %v", entries, err)
		}
	})
	t.Run("join service needs a pin", func(t *testing.T) {
		leaf, _ := issuedChain(t, false, joinName)
		if _, err := trustPinned(t.TempDir(), serveChain(t, leaf), ""); err == nil {
			t.Fatal("recorded a join service CA without a pin")
		}
	})
	t.Run("valid pinned service stays scoped", func(t *testing.T) {
		dir := t.TempDir()
		leaf, ca := issuedChain(t, false, joinName)
		cert, err := trustPinned(dir, serveChain(t, leaf), keyPin(ca))
		if err != nil {
			t.Fatalf("could not pin the join service CA: %v", err)
		}
		if !cert.Equal(ca) {
			t.Fatal("recorded a different certificate")
		}
		if _, err := os.Stat(filepath.Join(dir, "trusted-certs.pem")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("join service CA escaped its forwarding profile: %v", err)
		}
	})
}
