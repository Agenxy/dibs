// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/transport"
)

// One selection binds address, transport and credential mode. The profile
// is read per attempt. Supgang resolution is reserved for a changed selection
// or a refused dial.
type bridgeProfile struct {
	dir, base, peer string
	kind            localtransport.Kind
	joined          bool
}

func bridgeProfileAt(dir string) (bridgeProfile, error) {
	joined, err := joinedHostProfile(dir)
	if err != nil {
		return bridgeProfile{}, err
	}
	cfg, err := checkedBoardConfig(dir)
	if err != nil {
		return bridgeProfile{}, err
	}
	if joined && cfg.Addr != "" && cfg.ClientTransport == string(localtransport.HTTPS) {
		// Default-profile join publishes a complete HTTPS target. The
		// local harness recipe's inherited address and transport can
		// still describe the retired board until the harness restarts.
		return bridgeProfile{dir: dir, base: schemeTLS + hostPort(cfg.Addr), kind: localtransport.HTTPS, joined: true}, nil
	}
	kind, err := clientTransportIn(dir)
	if err != nil {
		return bridgeProfile{}, err
	}
	return bridgeProfile{
		dir: dir, base: originIn(dir), peer: strings.TrimSpace(os.Getenv(boardPeerEnv)), kind: kind, joined: joined,
	}, nil
}

type bridgeRoute struct {
	mu         sync.Mutex
	profile    bridgeProfile
	origin     string
	generation uint64 // changes when profile selection changes or is explicitly refreshed
	joined     joinedCredentialCache
}

func newBridgeRoute() (*bridgeRoute, error) {
	r := &bridgeRoute{}
	_, _, err := r.current(false)
	return r, err
}

func (r *bridgeRoute) current(refresh bool) (bridgeProfile, string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	selected, err := paths.SelectDir(false)
	if err != nil {
		return bridgeProfile{}, "", err
	}
	profile, err := bridgeProfileAt(selected.Dir)
	if err != nil {
		return bridgeProfile{}, "", err
	}
	if profile != r.profile || refresh {
		r.joined.clear()
		r.profile, r.origin = profile, resolveBoardOrigin(profile.base, profile.peer)
		r.generation++
	}
	return r.profile, r.origin, nil
}

type bridgeDirectoryTransport struct {
	route   *bridgeRoute
	mu      sync.Mutex
	profile bridgeProfile
	origin  string
	next    http.RoundTripper
	idle    interface{ CloseIdleConnections() }
}

func bridgeDaemonClient(route *bridgeRoute, timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout, Transport: &bridgeDirectoryTransport{route: route},
		CheckRedirect: localtransport.RefuseRedirect,
	}
}

func (t *bridgeDirectoryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	profile, origin, err := t.route.current(false)
	if err != nil {
		return nil, err
	}
	if call := credentialCallFrom(req); call != nil {
		if !call.route.verify(profile, origin) {
			return nil, errors.New("the managed credential's board selection changed")
		}
		if call.background {
			verified, err := t.route.credentialAuthority(profile, origin)
			if err != nil || call.route != verified {
				return nil, errors.New("the managed worker's board authority changed")
			}
		}
	}
	base, err := url.Parse(origin)
	if err != nil {
		return nil, err
	}
	next := req.Clone(req.Context())
	next.URL.Scheme, next.URL.Host, next.URL.User = base.Scheme, base.Host, base.User
	// A fresh selection rebuilds the pool with the selected profile's trust.
	t.mu.Lock()
	if t.next == nil || profile != t.profile || origin != t.origin {
		if t.idle != nil {
			t.idle.CloseIdleConnections()
		}
		rt := http.DefaultTransport
		if base, ok := rt.(*http.Transport); ok {
			rt = base.Clone()
		}
		// The guarded transport verifies this selected directory before reading
		// its trust and credential as one profile snapshot.
		t.profile, t.origin = profile, origin
		guard := &guardedTransport{next: rt, dir: profile.dir, bridgeProfile: &profile}
		t.idle = guard
		t.next = transport.Stamp(guard)
	}
	roundTripper := t.next
	t.mu.Unlock()
	resp, err := roundTripper.RoundTrip(next)
	if profile.joined && joinedAuthorityRefused(resp, err) {
		t.route.joined.clear()
	}
	return resp, err
}

func joinedAuthorityRefused(resp *http.Response, err error) bool {
	return err != nil || resp != nil &&
		(resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden)
}

func (p bridgeProfile) verify() error {
	current, err := bridgeProfileAt(p.dir)
	if err != nil {
		return err
	}
	if current != p {
		return errors.New("the selected Dibs profile changed before this request was sent; " +
			"repeat the call using the current profile")
	}
	return nil
}

func (t *bridgeDirectoryTransport) CloseIdleConnections() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.idle != nil {
		t.idle.CloseIdleConnections()
	}
}

func rediscoverBoard(client *http.Client, previous *url.URL) (string, *http.Client, error) {
	if bridge, ok := client.Transport.(*bridgeDirectoryTransport); ok {
		_, origin, err := bridge.route.current(true)
		if err != nil {
			return "", nil, err
		}
		client.CloseIdleConnections()
		return originWithPath(origin, previous), bridgeDaemonClient(bridge.route, client.Timeout), nil
	}
	where := boardNow(previous)
	if previous == nil || where != previous.String() {
		client.CloseIdleConnections()
		client = daemonClient(client.Timeout)
	}
	return where, client, nil
}

func originWithPath(origin string, previous *url.URL) string {
	if previous == nil {
		return origin
	}
	path := previous.EscapedPath()
	if previous.RawQuery != "" {
		path += "?" + previous.RawQuery
	}
	return origin + path
}
