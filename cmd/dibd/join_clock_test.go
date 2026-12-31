// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"crypto/x509"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardconfig"
)

func TestUntrustedJoinStartupKeepsTheProvisionedCertificate(t *testing.T) {
	dir := t.TempDir()
	issue := func() (string, string, error) {
		t.Fatal("an untrusted clock tried to issue a certificate")
		return "", "", nil
	}
	if cert, err := joinStartupCertificate(dir, issue, false); err != nil || cert != nil {
		t.Fatalf("empty scratch join profile must be deferred: %v", err)
	}
	file, _, err := ensureBoardLeaf(dir, boardconfig.JoinCertFile, boardconfig.JoinKeyFile, []string{boardconfig.JoinTLSName})
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	served, err := joinStartupCertificate(dir, issue, false)
	if err != nil || served == nil {
		t.Fatalf("existing join TLS was not restored: %v", err)
	}
	after, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("unsynchronized startup replaced the existing leaf")
	}
	leaf, err := x509.ParseCertificate(served.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	ca := parseCert(t, filepath.Join(dir, "tls-ca.pem"))
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	options := x509.VerifyOptions{Roots: roots, DNSName: boardconfig.JoinTLSName}
	if _, err := leaf.Verify(options); err != nil {
		t.Fatal("a synchronized client would not trust the preserved certificate:", err)
	}
	options.CurrentTime = leaf.NotBefore.Add(-time.Minute)
	if _, err := leaf.Verify(options); err == nil {
		t.Fatal("a client whose clock predates the certificate accepted it")
	}
	if err := os.Remove(filepath.Join(dir, boardconfig.JoinKeyFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := joinStartupCertificate(dir, issue, false); err == nil {
		t.Fatal("a half-installed certificate did not fail loudly")
	}
}
