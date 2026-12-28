// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/agenxy/dibs/internal/bridgeoutage"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/notify"
)

type outageTimer interface{ Stop() bool }

const maxOutageTrustBytes = 1 << 20

// Only machine/UI boundaries are replaceable in tests. The normal follow,
// verified subscription, receipt publication and decisions remain production.
type bridgeOutageInputs struct {
	clocks  func() (bridgeoutage.Sample, error)
	network func() bool
	after   func(time.Duration, func()) outageTimer
	post    func(context.Context, string, notify.DeliveryReceipt) error
	remove  func(string) notify.Cleanup
}

func defaultOutageInputs() bridgeOutageInputs {
	return bridgeOutageInputs{
		clocks: bridgeoutage.ReadClocks, network: localNetworkAvailable,
		after: func(d time.Duration, fn func()) outageTimer { return time.AfterFunc(d, fn) },
		post:  notify.OutageBannerContext, remove: notify.WithdrawOutage,
	}
}

type outageOutput struct {
	action  bridgeoutage.Action
	gen     uint64
	binding string
}

type bridgeOutage struct {
	mu             sync.Mutex
	ctx            context.Context
	cancel         context.CancelFunc
	inputs         bridgeOutageInputs
	store          bridgeoutage.Store
	state          bridgeoutage.State
	receiptBinding string // notification identifier for the current attempt
	timer          outageTimer
	disabled       bool
	gen            uint64
	outputs        chan outageOutput
}

func newBridgeOutage(ctx context.Context, dir, origin, host string, input *bridgeOutageInputs) *bridgeOutage {
	joined, err := joinedHostProfile(dir)
	if err != nil || !joined || !localtransport.Supported() {
		return nil
	}
	info, err := os.Lstat(dir)
	if err != nil || !localtransport.OwnedDirectory(info) {
		return nil
	}
	current := func() (string, error) {
		now, err := os.Lstat(dir)
		if err != nil || !os.SameFile(info, now) {
			return "", errors.New("outage profile directory was replaced; old monitor ended")
		}
		return outageProfileBinding(dir, origin, host)
	}
	binding, err := current()
	if err != nil {
		slog.Warn("local outage monitor unavailable; coordination continues", "error", err)
		return nil
	}
	store := bridgeoutage.Store{
		Dir: dir, Binding: binding, LegacyBinding: legacyOutageProfileBinding(dir, host), Current: current,
	}
	record, err := store.Load()
	if err != nil {
		slog.Warn("local outage receipt is unknown; no alert will be invented", "error", err)
		return nil
	}
	selected := defaultOutageInputs()
	if input != nil {
		selected = *input
	}
	owned, cancel := context.WithCancel(ctx)
	m := &bridgeOutage{
		ctx: owned, cancel: cancel, inputs: selected, store: store,
		state: bridgeoutage.State{Latched: record.Attempted}, receiptBinding: record.Binding,
		outputs: make(chan outageOutput, 4),
	}
	go m.outputLoop()
	return m
}

func outageProfileIdentity(dir, host string) (string, error) {
	if host == "" {
		return "", errors.New("outage profile binding requires this machine's host identity")
	}
	joined, err := joinedHostProfile(dir)
	if err != nil || !joined {
		return "", errors.New("outage profile is no longer joined; old monitor ended")
	}
	if err := localtransport.CheckDirectoryBoundary(dir); err != nil {
		return "", err
	}
	physical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	selection := originIn(dir) + "\x00" + strings.TrimSpace(os.Getenv(boardPeerEnv))
	if !strings.HasPrefix(selection, "https://") {
		return "", errors.New("outage monitoring needs the joined profile's verified HTTPS selection")
	}
	return strings.Join([]string{"dibs-local-outage-v1", host, physical, selection}, "\x00"), nil
}

func outageProfileBinding(dir, origin, host string) (string, error) {
	identity, err := outageProfileIdentity(dir, host)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequest(http.MethodGet, origin, nil)
	if err != nil || req.URL.Scheme != "https" || req.URL.Host == "" || req.URL.User != nil {
		return "", errors.New("outage monitoring needs the joined bridge's verified HTTPS endpoint")
	}
	// This is the same origin handed to the stream and the same trust selection
	// the joined HTTPS transport uses, with no credential or network call.
	trust, err := joinedTrustFor(dir, req)
	if err != nil {
		return "", err
	}
	if trust.authority != "" {
		if len(trust.pem) > maxOutageTrustBytes {
			return "", errors.New("cannot inspect bounded public board trust for local outage notice")
		}
		ca, err := trust.forwardCA()
		if err != nil {
			return "", err
		}
		return outageBindingDigest(identity, []string{keyPin(ca)}), nil
	}
	keys, err := outageDirectTrustKeys(dir, trust.pinned, trust.own)
	if err != nil {
		return "", err
	}
	return outageBindingDigest(identity, keys), nil
}

func outageDirectTrustKeys(dir, pinned, own string) ([]string, error) {
	for _, file := range []struct{ name, content string }{{"trusted-certs.pem", pinned}, {"tls-ca.pem", own}} {
		if file.content != "" {
			if err := localtransport.AuthorityFile(filepath.Join(dir, file.name)); err != nil {
				return nil, err
			}
		}
	}
	if len(pinned)+len(own) > maxOutageTrustBytes {
		return nil, errors.New("cannot inspect bounded public board trust for local outage notice")
	}
	return outageTrustKeys([]byte(pinned + "\n" + own))
}

// The old monitor used only the general trust file, even for a forward.
// An exact old digest for this profile retains an already attempted notice.
func legacyOutageProfileBinding(dir, host string) string {
	identity, err := outageProfileIdentity(dir, host)
	if err != nil {
		return ""
	}
	path := filepath.Join(dir, "trusted-certs.pem")
	if err := localtransport.AuthorityFile(path); err != nil {
		return ""
	}
	body, err := os.ReadFile(path) // #nosec G304,G703 -- fixed public trust file in selected private profile.
	if err != nil || len(body) > maxOutageTrustBytes {
		return ""
	}
	keys, err := outageTrustKeys(body)
	if err != nil {
		return ""
	}
	return outageBindingDigest(identity, keys)
}

func outageBindingDigest(identity string, keys []string) string {
	digest := sha256.Sum256([]byte(identity + "\x00" + strings.Join(keys, ",")))
	return hex.EncodeToString(digest[:])
}

func outageTrustKeys(body []byte) ([]string, error) {
	roots, leaves := map[string]bool{}, map[string]bool{}
	for len(body) > 0 {
		block, rest := pem.Decode(body)
		if block == nil {
			break
		}
		body = rest
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, err
		}
		pin := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
		key := hex.EncodeToString(pin[:])
		leaves[key] = true
		if cert.IsCA {
			roots[key] = true
		}
	}
	if len(roots) == 0 {
		roots = leaves
	}
	if len(roots) == 0 {
		return nil, errors.New("no verified public trust identity for local outage notice")
	}
	keys := make([]string, 0, len(roots))
	for key := range roots {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys, nil
}

func localNetworkAvailable() bool {
	return bridgeoutage.NetworkAvailable()
}

func (m *bridgeOutage) observe(event bridgeoutage.Event) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.disabled || m.ctx.Err() != nil {
		return
	}
	if current, err := m.store.Current(); err != nil || current != m.store.Binding {
		m.disabled = true
		m.cancel()
		if m.timer != nil {
			m.timer.Stop()
		}
		return
	}
	now, err := m.inputs.clocks()
	if err != nil {
		now.Valid = false
	}
	now.Network = m.inputs.network()
	action := m.state.Observe(now, event)
	if m.timer != nil {
		m.timer.Stop()
	}
	m.applyActionLocked(action)
	if remaining, pending := m.state.Remaining(); pending {
		m.timer = m.inputs.after(remaining, func() { m.observe(bridgeoutage.Check) })
	}
}

// The caller holds mu: receipt changes and queued UI work share one generation.
func (m *bridgeOutage) applyActionLocked(action bridgeoutage.Action) {
	switch action {
	case bridgeoutage.None:
	case bridgeoutage.Attempt:
		claimed, err := m.store.Claim()
		if err != nil {
			slog.Warn("outage alert state unknown; no post requested", "error", err)
		} else if claimed {
			m.receiptBinding = m.store.Binding
			m.enqueue(outageOutput{action: action, gen: m.gen, binding: m.receiptBinding})
		}
	case bridgeoutage.Clear:
		if err := m.store.Clear(); err != nil {
			m.state.Latched = true
			slog.Warn("outage recovery receipt could not clear", "error", err)
		} else {
			m.gen++
			m.enqueue(outageOutput{action: action, gen: m.gen, binding: m.receiptBinding})
		}
	}
}

func (m *bridgeOutage) enqueue(output outageOutput) {
	select {
	case m.outputs <- output:
	default:
		slog.Warn("local outage notification adapter busy; no duplicate retry")
	}
}

func (m *bridgeOutage) outputLoop() {
	for {
		select {
		case <-m.ctx.Done():
			return
		case output := <-m.outputs:
			if m.ctx.Err() != nil {
				return
			}
			if output.action == bridgeoutage.Clear {
				result := m.inputs.remove(output.binding)
				slog.Info("outage notification cleanup", "state", result.State, "best_effort", true)
				continue
			}
			m.mu.Lock()
			current := !m.disabled && m.state.Latched && output.gen == m.gen && m.ctx.Err() == nil
			m.mu.Unlock()
			if !current {
				continue
			}
			if binding, err := m.store.Current(); err != nil || binding != m.store.Binding {
				m.close()
				return
			}
			err := m.inputs.post(m.ctx, output.binding, func(receipt notify.ReceiptData) {
				slog.Info("outage notification receipt", "state", receipt.State, "visibility", "unknown")
			})
			if err != nil {
				slog.Warn("outage notification unconfirmed; no retry in this episode", "error", err)
			}
		}
	}
}

func (m *bridgeOutage) close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.disabled = true
	m.cancel()
	if m.timer != nil {
		m.timer.Stop()
	}
}

func (m *bridgeOutage) lost(err error) {
	if m == nil || errors.Is(err, context.Canceled) && m.ctx.Err() != nil {
		return
	}
	var authority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var certificate x509.CertificateInvalidError
	var roots x509.SystemRootsError
	var record tls.RecordHeaderError
	_, refused := localtransport.RefusalHint(err)
	if refused || errors.As(err, &authority) || errors.As(err, &hostname) || errors.As(err, &certificate) ||
		errors.As(err, &roots) || errors.As(err, &record) {
		m.mu.Lock()
		m.state = bridgeoutage.State{Latched: m.state.Latched}
		m.gen++
		if m.timer != nil {
			m.timer.Stop()
		}
		m.mu.Unlock()
		return // trust/credential repair, not an elapsed reachability verdict
	}
	m.observe(bridgeoutage.Lost)
}
