// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/cliadmin"
	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/serviceauth"
	"github.com/agenxy/dibs/internal/transport"
)

const clientTransportEnv = "DIBS_TRANSPORT"

// The explicit target kind accompanies the selected profile, rather than
// guessing that any loopback port is this directory's daemon. HTTPS legacy
// addresses remain safe; a legacy plaintext forward gets the local IPC refusal
// and migration hint instead of silently receiving a secret.
func clientTransportIn(dir string) (localtransport.Kind, error) {
	value := os.Getenv(clientTransportEnv)
	if value == "" {
		cfg, err := boardconfig.Load(dir)
		var unknown *boardconfig.UnknownSettingsError
		if err != nil && !errors.As(err, &unknown) {
			return "", err
		}
		value = cfg.ClientTransport
	}
	if value == "" {
		value = string(localtransport.Local)
		if strings.EqualFold(statedScheme(rawAddrIn(dir)), "https") {
			value = string(localtransport.HTTPS)
		}
	}
	return localtransport.Parse(value)
}

func (g *guardedTransport) secureRoundTrip(r *http.Request, dir string) (*http.Response, error) {
	var kind localtransport.Kind
	if g.bridgeProfile != nil {
		kind = g.bridgeProfile.kind
	} else {
		var err error
		kind, err = clientTransportIn(dir)
		if err != nil {
			return nil, err
		}
	}
	cliSession := r.URL.Path == cliadmin.Path || r.Header.Get(cliadmin.Header) != "" ||
		r.Header.Get(cliadmin.StepUpHeader) != ""
	if kind != localtransport.Local && cliSession {
		return nil, errors.New("CLI admin sessions require private local IPC; use the board's local profile")
	}
	if r.Header.Get(hostauth.Header) != "" && kind != localtransport.HTTPS {
		return nil, errors.New("joined host credentials require the verified HTTPS transport")
	}
	if r.Header.Get(serviceauth.Header) != "" && kind != localtransport.HTTPS {
		return nil, errors.New("service credentials require the verified HTTPS transport")
	}
	forward, err := requestTransportTrust(dir, r)
	if err != nil {
		return nil, err
	}
	rt, err := g.transportFor(dir, kind, forward)
	if err != nil {
		return nil, err
	}
	// Publication can run between selecting the URL and reading the key and
	// trust. Check the selection after both reads and before any network I/O.
	if g.bridgeProfile != nil {
		if err := g.bridgeProfile.verify(); err != nil {
			return nil, err
		}
	}
	return rt.RoundTrip(r)
}

func requestTransportTrust(dir string, r *http.Request) (forwardTrust, error) {
	if r.Header.Get(hostauth.Header) == "" {
		return forwardTrustFor(dir, r)
	}
	trust, err := joinedTrustFor(dir, r)
	if call := credentialCallFrom(r); err == nil && call != nil && call.route.trust != trust.fingerprint() {
		return forwardTrust{}, errors.New("the managed credential's joined board trust changed")
	}
	return trust, err
}

func (g *guardedTransport) transportFor(
	dir string, kind localtransport.Kind, forward forwardTrust,
) (http.RoundTripper, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.secure == nil || g.secureDir != dir || g.secureKind != kind || g.secureForward != forward {
		if old, ok := g.secure.(interface{ CloseIdleConnections() }); ok {
			old.CloseIdleConnections()
		}
		base, ok := g.next.(*http.Transport)
		if !ok {
			return nil, fmt.Errorf("board client has no verifiable HTTP transport; " +
				"use the shared local IPC or verified HTTPS client")
		}
		base = base.Clone()
		base.TLSClientConfig = transport.BoardTLSConfig(base.TLSClientConfig)
		if err := forward.configure(base.TLSClientConfig, dir); err != nil {
			return nil, err
		}
		g.secure = localtransport.RoundTripper(dir, kind, base)
		g.secureDir, g.secureKind, g.secureForward = dir, kind, forward
	}
	return g.secure, nil
}

func localSecret() (string, error) {
	selected, err := paths.SelectDir(false)
	if err != nil {
		return "", err
	}
	return localSecretIn(selected.Dir)
}

func localSecretIn(dir string) (string, error) {
	if localtransport.Supported() {
		if err := localtransport.CheckDir(dir, false); err != nil {
			return "", err
		}
		if err := localtransport.PrivateFile(filepath.Join(dir, "local.secret"), false); err != nil {
			return "", err
		}
	}
	// #nosec G304 -- directory selected from this CLI's local configuration.
	b, err := os.ReadFile(filepath.Join(dir, "local.secret"))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

func (g *guardedTransport) CloseIdleConnections() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if rt, ok := g.secure.(interface{ CloseIdleConnections() }); ok {
		rt.CloseIdleConnections()
	}
}
