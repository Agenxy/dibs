// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package transport

import (
	"crypto/tls"
	"slices"

	"golang.org/x/crypto/acme"
)

// BoardTLSConfig keeps a board connection on TLS 1.3 with the
// X25519/ML-KEM-768 hybrid key exchange. A base may supply certificates,
// trust, or ALPN. Cloning keeps the policy local to the board connection.
func BoardTLSConfig(base *tls.Config) *tls.Config {
	config := base.Clone()
	if config == nil {
		config = &tls.Config{}
	}
	config.MinVersion = tls.VersionTLS13
	config.CurvePreferences = []tls.CurveID{tls.X25519MLKEM768}
	return config
}

// ACMEServerTLSConfig distinguishes certificate validation from board traffic.
// The HTTP server closes the validation connection after the handshake because
// it has no handler for the acme-tls/1 protocol.
func ACMEServerTLSConfig(certificate func(*tls.ClientHelloInfo) (*tls.Certificate, error)) *tls.Config {
	board := BoardTLSConfig(nil)
	board.GetCertificate = certificate
	board.NextProtos = []string{"h2", "http/1.1"}

	validation := BoardTLSConfig(nil)
	validation.GetCertificate = certificate
	validation.NextProtos = []string{acme.ALPNProto}
	validation.CurvePreferences = nil
	validation.SessionTicketsDisabled = true
	board.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		if slices.Equal(hello.SupportedProtos, validation.NextProtos) {
			return validation, nil
		}
		return nil, nil
	}
	return board
}
