// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package transport

import (
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/acme"
)

func TestACMEValidationTLSCannotReachTheBoard(t *testing.T) {
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	defer fixture.Close()
	pair := &fixture.TLS.Certificates[0]
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "board application")
	})
	board := httptest.NewUnstartedServer(handler)
	board.TLS = ACMEServerTLSConfig(func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		return pair, nil
	})
	board.StartTLS()
	defer board.Close()
	addr := board.Listener.Addr().String()
	clientConfig := fixture.Client().Transport.(*http.Transport).TLSClientConfig
	for _, peer := range []struct {
		name string
		alpn []string
	}{
		{"h2", []string{"h2"}},
		{"http1", []string{"http/1.1"}},
		{"mixed", []string{acme.ALPNProto, "http/1.1"}},
		{"no-alpn", nil},
	} {
		t.Run(peer.name, func(t *testing.T) {
			config := clientConfig.Clone()
			config.MinVersion = tls.VersionTLS13
			config.CurvePreferences = []tls.CurveID{tls.X25519}
			config.NextProtos = peer.alpn
			conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", addr, config)
			if err == nil {
				_ = conn.Close()
				t.Fatal("classical-only client reached the board listener outside ACME validation")
			}
		})
	}
	validation := clientConfig.Clone()
	validation.MinVersion = tls.VersionTLS13
	validation.CurvePreferences = []tls.CurveID{tls.X25519}
	validation.NextProtos = []string{acme.ALPNProto}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", addr, validation)
	if err != nil {
		t.Fatalf("classical ACME validator was refused: %v", err)
	}
	defer func() { _ = conn.Close() }()
	state := conn.ConnectionState()
	if state.Version != tls.VersionTLS13 || state.CurveID != tls.X25519 || state.NegotiatedProtocol != acme.ALPNProto {
		t.Fatalf("validation negotiated %s %s %q", tls.VersionName(state.Version), state.CurveID, state.NegotiatedProtocol)
	}
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	// The server can close before the write arrives. A validator that sends
	// an HTTP request after the handshake must receive no application bytes.
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: board.example\r\n\r\n")
	data, err := io.ReadAll(conn)
	if len(data) != 0 || (err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, syscall.ECONNRESET)) {
		t.Fatalf("ACME did not close cleanly after the handshake: %q / %v", data, err)
	}

	boardClientConfig := BoardTLSConfig(clientConfig)
	boardClientConfig.NextProtos = []string{"http/1.1"}
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{TLSClientConfig: boardClientConfig}}
	defer client.CloseIdleConnections()
	response, err := client.Get(board.URL + "/mcp")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil || !strings.Contains(string(body), "board application") || response.TLS.CurveID != tls.X25519MLKEM768 {
		t.Fatalf("hybrid board traffic failed: %q %s / %v", body, response.TLS.CurveID, err)
	}
}
