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

func TestJoinedRenewalUsesItsProvenTimeForTheNewLeaf(t *testing.T) {
	dir := t.TempDir()
	issue := func() (string, string, error) {
		return ensureBoardLeaf(dir, boardconfig.JoinCertFile, boardconfig.JoinKeyFile, []string{boardconfig.JoinTLSName})
	}
	file, key, err := issue()
	if err != nil {
		t.Fatal(err)
	}
	pair, err := loadPrivateTLSKeyPair(file, key)
	if err != nil {
		t.Fatal(err)
	}
	old := parseCert(t, file)
	proven := old.NotAfter.Add(-time.Hour)
	r := newManagedRenewal(pair, issue)
	r.clock = func() (time.Time, bool) { return proven, true }
	renewed, err := r.get(nil)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(renewed.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if !leaf.NotAfter.Equal(proven.Add(leafLifetime)) || !leaf.NotBefore.Equal(proven.Add(-time.Hour)) {
		t.Fatalf("renewal issued from the raw clock: validity %s to %s, proven time %s", leaf.NotBefore, leaf.NotAfter, proven)
	}
	roots := x509.NewCertPool()
	roots.AddCert(parseCert(t, filepath.Join(dir, "tls-ca.pem")))
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots: roots, DNSName: boardconfig.JoinTLSName, CurrentTime: proven,
	}); err != nil {
		t.Fatalf("the synchronized client cannot verify the renewed leaf: %v", err)
	}
}
