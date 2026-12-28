// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
)

type forwardTrust struct {
	authority string
	pem       string
	joined    bool
	pinned    string
	own       string
}

func forwardTrustName(authority string) string {
	return fmt.Sprintf("forward-ca-%x.pem", sha256.Sum256([]byte(authority)))
}

func recordForwardTrust(ctx context.Context, dir, authority, pin string, certs []*x509.Certificate) (string, error) {
	if pin == "" || !boardconfig.LoopbackAuthority(authority) {
		return "", errors.New("joined-host forwards require a literal loopback host:port and --pin " +
			"with the key from dibs fingerprint --join on the hub")
	}
	ca := certs[len(certs)-1]
	if !ca.IsCA {
		return "", errors.New("joined-host TLS did not serve its board CA; check the hub's [join] listener")
	}
	if err := verifyPinnedTrust(ctx, certs, authority, boardconfig.JoinTLSName, pin); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	name := forwardTrustName(authority)
	record := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw})
	if err := publishProfileFile(dir, name, string(record)); err != nil {
		return "", err
	}
	return filepath.Join(dir, name), nil
}

func forwardTrustFor(dir string, r *http.Request) (forwardTrust, error) {
	if r.URL.Scheme != "https" || !boardconfig.LoopbackAuthority(r.URL.Host) {
		return forwardTrust{}, nil
	}
	record, err := localtransport.ReadPrivateFile(filepath.Join(dir, forwardTrustName(r.URL.Host)))
	if errors.Is(err, os.ErrNotExist) {
		return forwardTrust{}, nil
	}
	if err != nil {
		return forwardTrust{}, fmt.Errorf("read forwarding trust for %s: %w; run dibs trust with the board pin",
			r.URL.Host, err)
	}
	if r.Header.Get("X-Dibs-Local") != "" {
		return forwardTrust{}, errors.New("joined-host forwards require an enrolled host; " +
			"run dibs host import in the join profile")
	}
	return forwardTrust{authority: r.URL.Host, pem: string(record)}, nil
}

func (f forwardTrust) configure(config *tls.Config, dir string) error {
	if f.authority == "" {
		if f.joined {
			config.RootCAs = trustedPoolFrom([]byte(f.pinned), []byte(f.own))
		} else {
			config.RootCAs = trustedPoolIn(dir)
		}
		return nil
	}
	ca, err := f.forwardCA()
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	config.RootCAs = roots
	config.ServerName = boardconfig.JoinTLSName
	return nil
}

func (f forwardTrust) forwardCA() (*x509.Certificate, error) {
	block, extra := pem.Decode([]byte(f.pem))
	if block == nil || block.Type != "CERTIFICATE" || len(extra) != 0 {
		return nil, f.badTrust()
	}
	ca, err := x509.ParseCertificate(block.Bytes)
	if err != nil || !ca.IsCA {
		return nil, f.badTrust()
	}
	return ca, nil
}

// Use the same trust bytes for joined identity verification, the cache key,
// and the actual TLS transport. A changed pin replaces the transport pool.
func joinedTrustFor(dir string, r *http.Request) (forwardTrust, error) {
	f, err := forwardTrustFor(dir, r)
	if err != nil {
		return f, err
	}
	f.joined = true
	if f.authority == "" {
		pinned, own := boardTrustRoots(dir)
		f.pinned, f.own = string(pinned), string(own)
	}
	return f, nil
}

func (f forwardTrust) fingerprint() [sha256.Size]byte {
	return sha256.Sum256([]byte(f.authority + "\x00" + f.pem + "\x00" + f.pinned + "\x00" + f.own))
}

func (f forwardTrust) badTrust() error {
	return fmt.Errorf("invalid forwarding trust for %s; run dibs trust with the board pin", f.authority)
}

func fingerprintJoin() error {
	dir := paths.DataDir()
	cfg, err := boardconfig.Load(dir)
	if err != nil {
		return err
	}
	if cfg.Join.Addr == "" {
		return errors.New("no joined-host listener configured; set [join] addr and restart dibd")
	}
	certFile := filepath.Join(dir, boardconfig.JoinCertFile)
	raw, err := os.ReadFile(certFile) // #nosec G304 -- selected data directory and fixed filename
	if err != nil {
		return fmt.Errorf("no joined-host certificate at %s; start dibd with [join] addr configured", certFile)
	}
	cert, err := lastCertificate(raw)
	if err != nil {
		return fmt.Errorf("%s: %w", certFile, err)
	}
	printCertificateFingerprint(cert)
	fmt.Printf("\nTo forward this listener over Supgang, run on the hub:\n  supgang expose dibs %s\n", port(cfg.Join.Addr))
	return nil
}

func printCertificateFingerprint(cert *x509.Certificate) {
	fmt.Printf("SHA256:%s\n", fingerprint(cert.Raw))
	fmt.Printf("key pin %s\n", keyPin(cert))
	fmt.Printf("expires %s\n", cert.NotAfter.Format("2006-01-02"))
}
