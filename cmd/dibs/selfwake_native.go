// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/mcp"
)

type nativeMailboxProof struct {
	route             bridgeCredentialRoute
	physical, logical string
	agent, token      string
	pid               int
	started           string
}

type nativeMailboxHandoff struct {
	Board     string `json:"board"`
	Authority string `json:"authority"`
	Physical  string `json:"physical"`
	Logical   string `json:"logical"`
	Agent     string `json:"agent"`
	PID       int    `json:"pid"`
	Started   string `json:"started"`
}

func recordNativeWakeStream(key string, proof *nativeMailboxProof) {
	liveWake.mu.Lock()
	defer liveWake.mu.Unlock()
	if st := liveWake.streams[key]; st != nil {
		st.Native = &nativeMailboxHandoff{
			Board: proof.route.board, Authority: proof.route.activation(),
			Physical: proof.physical, Logical: proof.logical, Agent: proof.agent, PID: proof.pid, Started: proof.started,
		}
	}
}

func (iw *inboxWatcher) restoreNativeMailbox(bootstraps []*bridgeBootstrap, client *http.Client, carried wakeHandoff) {
	if len(bootstraps) == 0 || bootstraps[0] == nil || carried.Native == nil {
		return
	}
	b := bootstraps[0]
	h := carried.Native
	where, err := credentialRouteFor(b.route)
	if err != nil || h == nil || h.Board != where.board || h.Authority != where.activation() ||
		h.Agent != carried.Key || h.PID != os.Getpid() || h.Started != bridgeStarted() {
		return
	}
	proof := &nativeMailboxProof{
		route: where, physical: h.Physical, logical: h.Logical,
		agent: h.Agent, token: carried.Token, pid: h.PID, started: h.Started,
	}
	if !proof.current(client) {
		return
	}
	iw.mu.Lock()
	defer iw.mu.Unlock()
	if iw.native == nil {
		iw.native = map[string]*nativeMailboxProof{}
	}
	iw.native[carried.Token] = proof
}

func (p *nativeMailboxProof) current(client *http.Client) bool {
	if p == nil {
		return true
	}
	if p.pid != os.Getpid() || p.started != bridgeStarted() || nativeClaudeSession() != "claude:"+p.physical ||
		!ownPrincipalLane(p.route.profile.dir, p.physical) {
		return false
	}
	transport, ok := client.Transport.(*bridgeDirectoryTransport)
	if !ok {
		return false
	}
	where, err := credentialRouteFor(transport.route)
	if err != nil || where != p.route {
		return false
	}
	record, err := p.route.store("claude:" + p.physical).read()
	if err != nil {
		return false
	}
	return sameBridgeCredential(record.Token, p.token) || record.Explicit[fmtNonceDigest(p.token)] == p.agent
}

// Qualify from the completed native lifecycle, never from caller metadata or
// the presence of a token. A genuine ChildID never acquires this proof.
func (b *bridgeBootstrap) observeNativeMailbox(
	call *bridgeCredentialCall, next func([]byte, []byte),
) func([]byte, []byte) {
	return func(sent, reply []byte) {
		b.noteNativeMailboxReply(call, sent, reply)
		if next != nil {
			next(sent, reply)
		}
	}
}

type nativeMailboxObservation struct {
	id, token, logical string
	renew              *inboxStream
}

func (b *bridgeBootstrap) noteNativeMailboxReply(call *bridgeCredentialCall, sent, reply []byte) {
	if b.watcher == nil || !call.nativeVerified || call.childID != "" ||
		call.route.profile.joined || call.route.profile.kind != localtransport.Local {
		return
	}
	o := nativeMailboxObservation{id: agentIDIn(reply), token: agentTokenIn(reply), logical: argIn(sent, "session_id")}
	if toolNameOf(sent) != "register" && toolNameOf(sent) != "resume" {
		o = b.watcher.retainedNativeReply(call, reply)
	}
	if o.id == "" || o.token == "" || o.logical == "" {
		return
	}
	b.watcher.mu.Lock()
	if b.watcher.native == nil {
		b.watcher.native = map[string]*nativeMailboxProof{}
	}
	b.watcher.native[o.token] = &nativeMailboxProof{
		route: call.route, physical: call.session, logical: o.logical, agent: o.id,
		token: o.token, pid: os.Getpid(), started: bridgeStarted(),
	}
	b.watcher.mu.Unlock()
	b.managedRoutes.Store(fmtNonceDigest(o.token), call.route)
	if o.renew != nil {
		s := o.renew.source
		b.watcher.startFor(b.workerContext(), s.client, s.url, s.secret, o.id, o.token, 0)
	}
}

// A successful authenticated check-in can change a qualified seat's logical
// binding. Renew only the retained native qualification, never an arbitrary token.
func (iw *inboxWatcher) retainedNativeReply(call *bridgeCredentialCall, reply []byte) nativeMailboxObservation {
	var envelope struct {
		Error  json.RawMessage `json:"error"`
		Result struct {
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if json.Unmarshal(reply, &envelope) != nil || len(envelope.Error) != 0 || envelope.Result.IsError {
		return nativeMailboxObservation{}
	}
	iw.mu.Lock()
	old := iw.native[call.token]
	var renew *inboxStream
	if old != nil {
		renew = iw.streams[old.agent]
	}
	iw.mu.Unlock()
	if old == nil || renew == nil || old.route != call.route || old.physical != call.session ||
		!old.current(renew.source.client) {
		return nativeMailboxObservation{}
	}
	return nativeMailboxObservation{id: old.agent, token: old.token, logical: old.logical, renew: renew}
}

func (s wakeDigestSource) confirmNative() bool {
	if s.native == nil {
		return true
	}
	if !s.native.current(s.client) {
		return false
	}
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": "dibs-native-mailbox", "method": mcp.NativeMailboxMethod,
		"params": map[string]any{"token": s.token, "logical_session": s.native.logical},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := s.request(ctx, body)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	var reply struct {
		Result struct {
			OK bool `json:"ok"`
		} `json:"result"`
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if json.NewDecoder(resp.Body).Decode(&reply) != nil {
		return false
	}
	// An old daemon can still serve the ordinary primary route, which owns
	// this exact session without companion authority. Missing support is NOT
	// confirmation for a logically scoped extra or replacement mailbox.
	return reply.Result.OK || reply.Error != nil && reply.Error.Code == -32601 && s.native.logical == s.session
}

func (st *inboxStream) confirmNativeRoute() bool {
	if st.source.confirmNative() {
		st.nativeRefused = false
		return true
	}
	if !st.nativeRefused {
		slog.Warn("native mailbox delivery is unconfirmed; no self-wake claim will be held",
			"agent", st.key, "hint", "extra and replacement mailboxes need a daemon with native companion support; "+
				"otherwise verify this bridge's native principal, selected board and saved credential")
		st.nativeRefused = true
	}
	return false
}

func (iw *inboxWatcher) nativeCurrent() bool {
	iw.mu.Lock()
	var sources []wakeDigestSource
	for _, st := range iw.streams {
		sources = append(sources, st.source)
	}
	iw.mu.Unlock()
	for _, s := range sources {
		if s.native != nil && !s.native.current(s.client) {
			iw.mu.Lock()
			if st := iw.streams[s.key]; st != nil && st.source.native == s.native {
				delete(iw.native, st.token)
				iw.stopSource(st)
			}
			iw.mu.Unlock()
			return false
		}
	}
	return true
}

// A local release or credential replacement during the HTTP refresh must
// invalidate its captured cohort before the shared writer uses that text.
func (iw *inboxWatcher) nativeFence() func() bool {
	iw.mu.Lock()
	streams := make(map[string]*inboxStream, len(iw.streams))
	for key, st := range iw.streams {
		streams[key] = st
	}
	iw.mu.Unlock()
	return func() bool {
		iw.mu.Lock()
		defer iw.mu.Unlock()
		if len(streams) != len(iw.streams) {
			return false
		}
		for key, st := range streams {
			if st.released || iw.streams[key] != st {
				return false
			}
		}
		return true
	}
}
