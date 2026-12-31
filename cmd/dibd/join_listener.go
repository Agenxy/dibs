// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/mcp"
	xport "github.com/agenxy/dibs/internal/transport"
)

func startJoin(ctx context.Context, cfg boardconfig.JoinConfig, dir string, eng *engine.Engine,
	taskKey string, human *humanAPI, stop context.CancelFunc,
) (<-chan error, func(), error) {
	if cfg.Addr == "" {
		return nil, func() {}, nil
	}
	if err := cfg.Validate(); err != nil {
		return nil, nil, err
	}
	issue := joinedLeafIssuer(dir)
	now, trusted := eng.AccessTime()
	cert, err := joinStartupCertificate(dir, func() (string, string, error) { return issue(now) }, trusted)
	if err != nil {
		return nil, nil, fmt.Errorf("prepare joined-host TLS: %w", err)
	}
	if cert == nil {
		slog.Warn("joined listener waiting for a provisioned certificate",
			"hint", "synchronize the server clock and restart dibd to provision the joined listener")
		return nil, func() {}, nil
	}
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return nil, nil, fmt.Errorf("join listener: %w; select a free [join] addr", err)
	}
	srv := &http.Server{
		Handler: joinedOnlyHandler(eng, taskKey, human), TLSConfig: xport.BoardTLSConfig(nil),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second,
	}
	renewer := newManagedRenewal(*cert, issue)
	renewer.clock = eng.AccessTime
	srv.TLSConfig.GetCertificate = renewer.get
	failure := make(chan error, 1)
	go func() {
		if err := srv.ServeTLS(ln, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			failure <- fmt.Errorf("join listener stopped: %w", err)
			stop()
		}
	}()
	slog.Info("joined-host TLS listener up", "addr", cfg.Addr, "service_name", boardconfig.JoinTLSName)
	return failure, func() { _ = srv.Close(); _ = ln.Close() }, nil
}

func joinedLeafIssuer(dir string) func(time.Time) (string, string, error) {
	return func(now time.Time) (string, string, error) {
		return ensureBoardLeafAt(dir, boardconfig.JoinCertFile, boardconfig.JoinKeyFile,
			[]string{boardconfig.JoinTLSName}, now)
	}
}

func joinStartupCertificate(
	dir string, issue func() (string, string, error), trusted bool,
) (*tls.Certificate, error) {
	if trusted {
		certFile, keyFile, err := issue()
		if err != nil {
			return nil, err
		}
		pair, err := loadPrivateTLSKeyPair(certFile, keyFile)
		return &pair, err
	}
	certFile, keyFile := filepath.Join(dir, boardconfig.JoinCertFile), filepath.Join(dir, boardconfig.JoinKeyFile)
	_, certErr := os.Lstat(certFile)
	_, keyErr := os.Lstat(keyFile)
	if errors.Is(certErr, os.ErrNotExist) && errors.Is(keyErr, os.ErrNotExist) {
		return nil, nil
	}
	pair, err := loadPrivateTLSKeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	caPair, err := loadPrivateTLSKeyPair(filepath.Join(dir, "tls-ca.pem"), filepath.Join(dir, "tls-ca-key.pem"))
	if err != nil {
		return nil, err
	}
	return checkedStoredJoinPair(pair, caPair)
}

// Serve only the existing matching leaf of the stored CA. Certificate date
// checks at the TLS client are unchanged; the unsynchronized server's clock
// cannot date, renew or replace a certificate.
func checkedStoredJoinPair(pair, caPair tls.Certificate) (*tls.Certificate, error) {
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, err
	}
	ca, err := x509.ParseCertificate(caPair.Certificate[0])
	if err != nil {
		return nil, err
	}
	if err := errors.Join(leaf.VerifyHostname(boardconfig.JoinTLSName), leaf.CheckSignatureFrom(ca)); err != nil {
		return nil, err
	}
	return &pair, nil
}

func joinedOnlyHandler(eng *engine.Engine, taskKey string, human *humanAPI) http.Handler {
	mux := http.NewServeMux()
	server := mcp.New(eng)
	server.SetTaskKey(taskKey)
	mux.Handle("/mcp", server)
	registerWakeAPI(mux, eng, "")
	registerHostIdentityAPI(mux, eng.NodeID())
	// Keep the challenges, sessions, streams and answer claims used by the
	// main listener. A listener never owns a separate relay identity.
	human.registerJoinedRoutes(mux)
	gate := authGate{hostCredentials: eng}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "" {
			publicError(w, http.StatusForbidden, "E_HOST_SCOPE", "browser requests are unavailable on the join listener",
				"use the joined-host stdio bridge or ask the hub operator to open the board")
			return
		}
		if !gate.serveService(mux, w, r) && !gate.serveJoinedHost(mux, w, r) {
			publicError(w, http.StatusUnauthorized, "E_HOST_CREDENTIAL", "the join listener requires a host credential",
				"ask the hub admin to enroll this host, then run dibs host import in the join profile")
		}
	})
}
