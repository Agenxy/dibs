// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardlink

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/transport"
)

const (
	// TLSName gives the scoped certificate a name independent of TCP forwarding.
	TLSName      = "dibs-link.invalid"
	identityFile = "link-identity.pem"
)

// Identity holds only this board's private certificate and public verifier.
type Identity struct {
	cert tls.Certificate
	Pin  string
}

// OpenIdentity creates or loads the link-only key. A renewal keeps its pin.
func OpenIdentity(dir string, now time.Time) (Identity, error) {
	path := filepath.Join(dir, identityFile)
	raw, err := localtransport.ReadPrivateFile(path)
	var key ed25519.PrivateKey
	switch {
	case err == nil:
		pair, parseErr := tls.X509KeyPair(raw, raw)
		if parseErr != nil {
			return Identity{}, fmt.Errorf("read link identity: %w", parseErr)
		}
		var ok bool
		key, ok = pair.PrivateKey.(ed25519.PrivateKey)
		if !ok {
			return Identity{}, errors.New("link identity must use Ed25519")
		}
		if pair.Leaf != nil && now.After(pair.Leaf.NotBefore) && pair.Leaf.NotAfter.After(now.Add(30*24*time.Hour)) {
			return Identity{cert: pair, Pin: keyPin(pair.Leaf)}, nil
		}
	case errors.Is(err, os.ErrNotExist):
		_, key, err = ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return Identity{}, err
		}
	default:
		return Identity{}, fmt.Errorf("read private link identity: %w", err)
	}
	pair, raw, err := linkCertificate(key, now)
	if err != nil {
		return Identity{}, err
	}
	if err := publishIdentity(dir, path, raw); err != nil {
		return Identity{}, err
	}
	return Identity{cert: pair, Pin: keyPin(pair.Leaf)}, nil
}

func linkCertificate(key ed25519.PrivateKey, now time.Time) (tls.Certificate, []byte, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	cert := &x509.Certificate{
		SerialNumber: serial, DNSNames: []string{TLSName},
		NotBefore: now.Add(-5 * time.Minute), NotAfter: now.Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, key.Public(), key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	raw := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	raw = append(raw, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})...)
	pair, err := tls.X509KeyPair(raw, raw)
	return pair, raw, err
}

func publishIdentity(dir, path string, raw []byte) error {
	f, err := os.CreateTemp(dir, ".link-identity-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(f.Name(), path); err != nil || runtime.GOOS == "windows" {
		return err
	}
	// #nosec G304 -- the daemon's selected state directory.
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	if err := directory.Sync(); err != nil && !errors.Is(err, os.ErrInvalid) {
		return err
	}
	return nil
}

func keyPin(cert *x509.Certificate) string {
	digest := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(digest[:])
}

func checkCertificate(peer []*x509.Certificate, usage x509.ExtKeyUsage) (string, error) {
	if len(peer) != 1 {
		return "", errors.New("expected one link identity certificate")
	}
	cert := peer[0]
	if cert.PublicKeyAlgorithm != x509.Ed25519 || cert.CheckSignatureFrom(cert) != nil {
		return "", errors.New("invalid standalone link certificate")
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	if _, err := cert.Verify(x509.VerifyOptions{
		Roots: roots, DNSName: TLSName, KeyUsages: []x509.ExtKeyUsage{usage},
	}); err != nil {
		return "", err
	}
	return keyPin(cert), nil
}

// ListenerTLS requests a certificate for private proof of possession. A
// handler must also compare PeerPin with the writer's current link generation.
func (i Identity) ListenerTLS() *tls.Config {
	cfg := transport.BoardTLSConfig(nil)
	cfg.Certificates = []tls.Certificate{i.cert}
	cfg.ClientAuth = tls.RequestClientCert
	cfg.SessionTicketsDisabled = true
	return cfg
}

// PeerPin returns the proof verified by TLS and checks the link certificate shape.
func PeerPin(state *tls.ConnectionState) (string, error) {
	if state == nil {
		return "", errors.New("link authentication requires TLS")
	}
	return checkCertificate(state.PeerCertificates, x509.ExtKeyUsageClientAuth)
}

// ErrPeerPinMismatch identifies a TLS endpoint serving a different key.
var ErrPeerPinMismatch = errors.New("board-link key pin does not match; check the original invitation")

func (i Identity) clientTLS(pin string) *tls.Config {
	cfg := transport.BoardTLSConfig(nil)
	cfg.Certificates = []tls.Certificate{i.cert}
	cfg.ServerName = TLSName
	// The independently exchanged public-key pin is the trust anchor for
	// this self-signed certificate. VerifyConnection checks it on every dial.
	// #nosec G402 -- VerifyConnection authenticates the pinned key and validates the certificate.
	cfg.InsecureSkipVerify = true
	cfg.VerifyConnection = func(state tls.ConnectionState) error {
		actual, err := checkCertificate(state.PeerCertificates, x509.ExtKeyUsageServerAuth)
		if err != nil {
			return err
		}
		if actual != pin {
			return ErrPeerPinMismatch
		}
		return nil
	}
	return cfg
}

// CheckPeer confirms a pinned endpoint before reserving an enrollment locally.
func (i Identity) CheckPeer(ctx context.Context, addr, pin string) error {
	if !ValidAuthority(addr) || !validHex(pin, 32) {
		return errors.New("invalid board-link authority or pin")
	}
	dialer := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second}, Config: i.clientTLS(pin)}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	return conn.Close()
}

// Request sends one scoped request over a direct pinned TLS connection.
func (i Identity) Request(
	ctx context.Context, addr, pin, generation, method, route string, data []byte,
) ([]byte, error) {
	if !ValidAuthority(addr) || !validHex(pin, 32) {
		return nil, errors.New("invalid board-link authority or pin")
	}
	tr := &http.Transport{TLSClientConfig: i.clientTLS(pin), TLSHandshakeTimeout: 5 * time.Second}
	defer tr.CloseIdleConnections()
	c := &http.Client{
		Transport: tr, Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	r, err := http.NewRequestWithContext(ctx, method, "https://"+addr+route, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	r.Header.Set(Header, generation)
	r.Header.Set("Content-Type", "application/json")
	// #nosec G704 -- the operator authorizes and pins the endpoint, with redirects and proxying disabled.
	reply, err := c.Do(r)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reply.Body.Close() }()
	const responseLimit = 256 << 10
	body, err := io.ReadAll(io.LimitReader(reply.Body, responseLimit+1))
	if err != nil || len(body) > responseLimit {
		return nil, errors.New("invalid board-link reply")
	}
	if reply.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("board-link peer refused the request (HTTP %d); "+
			"check dibs link list on both boards", reply.StatusCode)
	}
	return body, nil
}
