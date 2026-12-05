// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestBoardHTTPClientsRequireHybridKeyExchange(t *testing.T) {
	for _, peer := range []struct {
		name    string
		version uint16
		group   tls.CurveID
	}{
		{"hybrid", tls.VersionTLS13, tls.X25519MLKEM768},
		{"classical", tls.VersionTLS13, tls.X25519},
		{"tls12", tls.VersionTLS12, tls.CurveP256},
	} {
		t.Run(peer.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				w.WriteHeader(http.StatusNoContent)
			}))
			srv.TLS = &tls.Config{MinVersion: peer.version, MaxVersion: peer.version, CurvePreferences: []tls.CurveID{peer.group}}
			srv.StartTLS()
			t.Cleanup(srv.Close)
			dir := t.TempDir()
			if err := os.Chmod(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			trust := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
			if err := os.WriteFile(filepath.Join(dir, "tls-ca.pem"), trust, 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("DIBS_DIR", dir)
			t.Setenv("DIBS_ADDR", srv.URL)
			t.Setenv("DIBS_TRANSPORT", "https")
			t.Setenv("DIBS_INVITE", "")
			t.Setenv("DIBS_BOARD_PEER", "")
			reresolveMCPEndpoint()
			t.Cleanup(reresolveMCPEndpoint)
			roots := x509.NewCertPool()
			roots.AddCert(srv.Certificate())
			for _, route := range []struct {
				name   string
				client *http.Client
			}{
				{"hub-and-relays", daemonClientIn(dir, time.Second)},
				{"blob-bytes", byteClient()},
				{"invitation", invitationClient(time.Second)},
				{"diagnostic", publicTLSProbeClient(roots)},
			} {
				t.Run(route.name, func(t *testing.T) {
					defer route.client.CloseIdleConnections()
					before := hits.Load()
					response, err := route.client.Get(srv.URL + "/mcp")
					if err != nil {
						if peer.group == tls.X25519MLKEM768 || hits.Load() != before {
							t.Fatalf("unexpected board round trip: %v, hits=%d", err, hits.Load()-before)
						}
						return
					}
					defer func() { _ = response.Body.Close() }()
					if peer.group != tls.X25519MLKEM768 {
						t.Fatalf("client accepted unsupported peer with %s %s", tls.VersionName(response.TLS.Version), response.TLS.CurveID)
					}
					if response.TLS.Version != tls.VersionTLS13 || response.TLS.CurveID != tls.X25519MLKEM768 ||
						response.StatusCode != http.StatusNoContent || hits.Load() != before+1 {
						t.Fatalf("unexpected board response: %d, %s %s, hits=%d", response.StatusCode,
							tls.VersionName(response.TLS.Version), response.TLS.CurveID, hits.Load()-before)
					}
				})
			}
			addr, err := url.Parse(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			chain, err := servedChain(addr.Host)
			if peer.group == tls.X25519MLKEM768 {
				if err != nil || len(chain) != 1 || !chain[0].Equal(srv.Certificate()) {
					t.Fatalf("trust probe did not see the certificate: %v / %v", chain, err)
				}
			} else if err == nil {
				t.Fatal("trust probe accepted a peer without X25519MLKEM768")
			}
		})
	}
}
