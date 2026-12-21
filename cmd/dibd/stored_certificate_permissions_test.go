// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/localtransport"
)

func TestGeneratedStoredCertificatesAreOwnerOnly(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("Unix file permission contract")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ensureSelfSignedCert(dir, "127.0.0.1:4777"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ensureBoardLeaf(dir, boardconfig.JoinCertFile, "tls-join-key.pem", []string{boardconfig.JoinTLSName}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ensureGuestCA(dir, netip.MustParseAddr("2001:db8::42")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"tls-ca.pem", "tls-cert.pem", boardconfig.JoinCertFile, "guest-ca.pem"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("stored certificate %s is not0600: %v %v", name, info, err)
		}
	}
}

func TestServingCertificateModeRepairPreservesLegacyIdentityBytes(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("Unix file permission contract")
	}
	dir := t.TempDir()
	names := []string{"tls-ca.pem", "tls-cert.pem", boardconfig.JoinCertFile, "guest-ca.pem", "trusted-certs.pem"}
	for _, name := range names {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("legacy identity: "+name), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tightenStoredCertificates(dir)
	for _, name := range names {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("legacy certificate mode: %v %v", info, err)
		}
		body, err := os.ReadFile(path)
		if err != nil || string(body) != "legacy identity: "+name {
			t.Fatal("legacy identity changed", name, err)
		}
	}
}
