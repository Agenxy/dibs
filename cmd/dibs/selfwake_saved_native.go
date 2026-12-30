// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
)

type savedNativeWake struct {
	nonceDigest string
	generation  uint64
}

func (r bridgeCredential) readyForNativeWake() bool {
	return r.Agent != "" && r.Token != "" && r.Nonce != "" &&
		!r.NonceRejected && r.ResumeID == "" && r.Replacement == nil &&
		!r.RotateOnAttach && r.Rotation == nil
}

func (r bridgeCredential) nativeWakeCustody() *savedNativeWake {
	if !r.readyForNativeWake() {
		return nil
	}
	return &savedNativeWake{nonceDigest: fmtNonceDigest(r.Nonce), generation: r.Generation}
}

func (c *bridgeCredentialCall) allowsSavedNativeWake(
	record bridgeCredential, route bridgeCredentialRoute, physical string,
) bool {
	return c == nil || c.nativeVerified && c.childID == "" && !c.secondary &&
		c.route == route && c.session == physical && sameBridgeCredential(c.token, record.Token)
}

func (p *nativeMailboxProof) savedWakeMatches(record bridgeCredential, route bridgeCredentialRoute) bool {
	return record.readyForNativeWake() && record.Agent == p.agent &&
		sameBridgeCredential(record.Token, p.token) && record.Transport == route.activation() &&
		record.Generation == p.saved.generation && fmtNonceDigest(record.Nonce) == p.saved.nonceDigest
}

// The old image may not have had a native route to hand over. Recover only
// this bridge's primary saved mailbox, using the live lane and the same board
// confirmation as a normal native subscription. A confirmed ordinary call
// can retry a missed startup attempt, without registering or opening another
// mailbox. Both entry points run on the request loop.
func (b *bridgeBootstrap) recoverSavedNativeWake(call *bridgeCredentialCall) {
	if !b.recoverSavedWake || b.wakeClient == nil || b.watcher == nil {
		return
	}
	scope := nativeClaudeCredentialScope()
	ref, record, route := b.savedManagedCredential(scope)
	custody := record.nativeWakeCustody()
	physical := strings.TrimPrefix(scope, "claude:")
	if custody == nil || route.profile.joined || route.profile.kind != localtransport.Local ||
		!b.watcher.sharedWaker().serves(physical) || physical != streamSession() ||
		!call.allowsSavedNativeWake(record, route, physical) {
		return
	}
	retry := call != nil
	if b.watcher.hasNativeWake(record.Agent, record.Token) || retry && !b.savedWakeChecking.CompareAndSwap(false, true) {
		return
	}
	b.rememberManagedHandoff(ref, record.Token, route)
	// A regular registration uses the physical UUID. Its managed replacement
	// uses exactly the nonce-derived scope assigned during registration.
	replacement := (bridgeCredentialCall{session: physical}).secondarySession("replacement:" + record.Nonce)
	source := wakeDigestSource{
		key: record.Agent, token: record.Token, session: physical, client: b.wakeClient,
		url: b.endpoint, secret: b.secret, worker: b.workerContext(),
	}
	proof := nativeMailboxProof{
		route: route, physical: physical, agent: record.Agent, token: record.Token,
		pid: os.Getpid(), started: bridgeStarted(), saved: custody,
	}
	b.streams.Go(func() {
		b.confirmSavedNativeWake(source, proof, replacement, retry)
	})
}

func (b *bridgeBootstrap) confirmSavedNativeWake(
	source wakeDigestSource, proof nativeMailboxProof, replacement string, retry bool,
) {
	if retry {
		defer b.savedWakeChecking.Store(false)
	}
	b.savedWakeMu.Lock()
	defer b.savedWakeMu.Unlock()
	if b.watcher.hasNativeWake(source.key, source.token) {
		return
	}
	ctx, cancel := context.WithTimeout(b.ctx, 5*time.Second)
	defer cancel()
	for _, logical := range []string{replacement, proof.physical} {
		proof.logical = logical
		source.native = &proof
		if source.confirmNativeContext(ctx) {
			b.watcher.startRecoveredNative(source)
			return
		}
	}
}

func (iw *inboxWatcher) hasNativeWake(key, token string) bool {
	iw.mu.Lock()
	defer iw.mu.Unlock()
	st := iw.streams[key]
	return st != nil && st.token == token && st.source.native != nil && !st.released
}

func (iw *inboxWatcher) startRecoveredNative(source wakeDigestSource) {
	waker := iw.sharedWaker()
	if !waker.serves(source.session) || source.session != streamSession() || !source.native.current(source.client) {
		return
	}
	iw.mu.Lock()
	defer iw.mu.Unlock()
	if st := iw.streams[source.key]; st != nil && (st.token != source.token || st.source.native != nil) {
		return // a lifecycle call or a fresher handoff already owns this stream
	}
	if iw.native == nil {
		iw.native = map[string]*nativeMailboxProof{}
	}
	iw.native[source.token] = source.native
	iw.startForLocked(source, 0, waker)
}
