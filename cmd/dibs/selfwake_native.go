// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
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
	return err == nil && (sameBridgeCredential(record.Token, p.token) || record.Explicit[fmtNonceDigest(p.token)] == p.agent)
}

// Qualify from the completed native lifecycle, never from caller metadata or
// the presence of a token. A genuine ChildID never acquires this proof.
func (b *bridgeBootstrap) observeNativeMailbox(call *bridgeCredentialCall, next func([]byte, []byte)) func([]byte, []byte) {
	return func(sent, reply []byte) {
		if b.watcher != nil && call.nativeVerified && call.childID == "" &&
			!call.route.profile.joined && call.route.profile.kind == localtransport.Local {
			id, token := agentIDIn(reply), agentTokenIn(reply)
			logical := argIn(sent, "session_id")
			if id != "" && token != "" && logical != "" {
				b.watcher.mu.Lock()
				if b.watcher.native == nil {
					b.watcher.native = map[string]*nativeMailboxProof{}
				}
				b.watcher.native[token] = &nativeMailboxProof{route: call.route, physical: call.session,
					logical: logical, agent: id, token: token, pid: os.Getpid(), started: bridgeStarted()}
				b.watcher.mu.Unlock()
				b.managedRoutes.Store(fmtNonceDigest(token), call.route)
			}
		}
		if next != nil {
			next(sent, reply)
		}
	}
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
		"params": map[string]any{"token": s.token, "logical_session": s.native.logical, "physical_session": s.native.physical},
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
	return reply.Result.OK || reply.Error != nil && reply.Error.Code == -32601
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
