// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
)

// Push for the protocol every shipping client actually speaks.
//
// Dibs already had server-push: subscriptions/listen (SEP-2575), verified end
// to end. But that is the 2026-07-28 method, and no shipping host negotiates
// 2026-07-28, so the push capability existed for a protocol nobody speaks and
// was absent from the one everybody does. Every real agent was left polling.
//
// 2025-11-25 does it in two parts rather than one:
//
//	POST resources/subscribe {uri}  : register interest, returns {}
//	GET  /mcp  Accept: text/event-stream: the space notifications arrive on
//
// The split is why this could not simply reuse serveSubscription: there, the
// POST that subscribes IS the stream. Here the subscription outlives any single
// request and has to be remembered against the session, and the stream is opened
// separately: possibly before the subscribe, possibly after, possibly
// reconnected after a drop.
//
// # Still not driving anything
//
// The client opens the space and asks. Dibs answers on a connection the
// client owns and can close at any moment, which is the same shape as
// await_events and the opposite of the shell-hook wrapper that was built and
// deleted. Nothing here reaches into a harness.
//
// # Scoping
//
// dibs://board is public: every agent may watch it. dibs://inbox is one
// agent's mail, so subscribing to it requires that agent's token, exactly as
// reading it does. The token is remembered with the subscription because the
// GET that opens the stream carries no body to put it in.

// legacySubs remembers what each session asked to watch.
//
// Keyed by Mcp-Session-Id, which the legacy handshake hands out at initialize,
// the only identifier that survives from the POST that subscribes to the GET
// that streams.
type legacySubs struct {
	mu sync.RWMutex
	// by session id → what that session watches.
	by map[string]*legacySub
}

type legacySub struct {
	board bool
	inbox bool
	// token scopes the inbox subscription to one agent. Held here because the
	// GET carries no body; it is the same token the client already proved it
	// holds when it subscribed.
	token             string
	releaseCredential func()
}

func newLegacySubs() *legacySubs { return &legacySubs{by: map[string]*legacySub{}} }

// add records a subscription, returning false if the URI is not one Dibs
// publishes.
//
// Unknown URIs are refused rather than silently accepted: a client that
// subscribes to a typo and then waits forever has been told nothing is
// happening, when in fact nobody was ever listening on its behalf.
func (l *legacySubs) add(session, uri, token string) bool {
	if session == "" {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	sub, ok := l.by[session]
	if !ok {
		sub = &legacySub{}
		l.by[session] = sub
	}
	switch uri {
	case "dibs://board":
		sub.board = true
	case "dibs://inbox":
		sub.inbox = true
		sub.token = token
	default:
		return false
	}
	return true
}

// setInbox exchanges the authenticated interest and returns its old hold.
// The caller closes the old hold after releasing both transport locks.
func (l *legacySubs) setInbox(session, token string, release func()) func() {
	l.mu.Lock()
	defer l.mu.Unlock()
	sub := l.by[session]
	if sub == nil {
		sub = &legacySub{}
		l.by[session] = sub
	}
	old := sub.releaseCredential
	sub.inbox, sub.token, sub.releaseCredential = true, token, release
	return old
}

// remove drops one subscription. Removing the last one leaves an empty record
// rather than deleting it, so a stream already open keeps a stable identity and
// simply stops matching.
func (l *legacySubs) remove(session, uri string) {
	var release func()
	l.mu.Lock()
	if sub := l.by[session]; sub != nil {
		switch uri {
		case "dibs://board":
			sub.board = false
		case "dibs://inbox":
			release = sub.releaseCredential
			sub.inbox, sub.token, sub.releaseCredential = false, "", nil
		}
	}
	l.mu.Unlock()
	if release != nil {
		release()
	}
}

// get returns a copy of what a session watches.
func (l *legacySubs) get(session string) legacySub {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if sub, ok := l.by[session]; ok {
		return *sub
	}
	return legacySub{}
}

// detach forgets a session and hands its credential release to the caller.
func (l *legacySubs) detach(session string) func() {
	l.mu.Lock()
	defer l.mu.Unlock()
	sub := l.by[session]
	delete(l.by, session)
	if sub == nil {
		return nil
	}
	return sub.releaseCredential
}

func (s *Server) dropEvictedLegacySession(session string) {
	var release func()
	s.sessions.mu.RLock()
	// A client can resubscribe with this ID before eviction is reported.
	// Keep the new subscription when the ID is already back in the store.
	if _, restored := s.sessions.ui[session]; !restored {
		release = s.legacy.detach(session)
	}
	s.sessions.mu.RUnlock()
	if release != nil {
		release()
	}
}

// subscribeParams is the legacy shape: a bare URI, plus the usual _meta.
type subscribeParams struct {
	URI  string         `json:"uri"`
	Meta map[string]any `json:"_meta"`
}

// handleLegacySubscribe records interest for this session.
func (s *Server) handleLegacySubscribe(r *http.Request, params json.RawMessage) (any, *rpcError) {
	var p subscribeParams
	_ = json.Unmarshal(params, &p)
	session := r.Header.Get("Mcp-Session-Id")
	if session == "" {
		return nil, &rpcError{Code: -32602, Message: "resources/subscribe needs a session; " +
			"call initialize first and send the Mcp-Session-Id header it returns"}
	}
	token, _ := p.Meta[metaTokenKey].(string)
	if p.URI == "dibs://inbox" && token == "" {
		return nil, &rpcError{
			Code: -32602,
			Message: "dibs://inbox is one agent's mail; subscribing needs that agent's token in _meta['" +
				metaTokenKey + "']",
		}
	}
	if p.URI == "dibs://inbox" {
		return s.subscribeLegacyInbox(r.Context(), session, token)
	}
	if !s.legacy.add(session, p.URI, token) {
		return nil, &rpcError{
			Code:    -32602,
			Message: "unknown resource " + p.URI + "; Dibs publishes dibs://board and dibs://inbox",
		}
	}
	return map[string]any{}, nil
}

// The legacy inbox interest exists independently of any GET connection.
// A client resubscribing after daemon restart can keep its old ID. Restore
// that ID and install the interest together so eviction covers both.
func (s *Server) subscribeLegacyInbox(ctx context.Context, session, token string) (any, *rpcError) {
	_, _, release, err := s.eng.BeginInboxSubscription(ctx, token, "")
	if err != nil {
		return nil, rpcErrFrom(err)
	}
	s.sessions.mu.Lock()
	var evicted string
	if _, known := s.sessions.ui[session]; !known {
		evicted = s.sessions.insertLocked(session, false, nil)
	}
	previous := s.legacy.setInbox(session, token, release)
	s.sessions.mu.Unlock()
	s.sessions.notifyEviction(evicted)
	if previous != nil {
		previous()
	}
	return map[string]any{}, nil
}

// handleLegacyUnsubscribe stops the flow without closing the stream, which may
// still be carrying another subscription.
//
// Cannot fail, and the signature says so. Unsubscribing from something you were
// not subscribed to is not an error: it is the state you asked for.
func (s *Server) handleLegacyUnsubscribe(r *http.Request, params json.RawMessage) any {
	var p subscribeParams
	_ = json.Unmarshal(params, &p)
	if session := r.Header.Get("Mcp-Session-Id"); session != "" {
		s.legacy.remove(session, p.URI)
	}
	return map[string]any{}
}

// serveLegacyStream is the GET side: the space notifications arrive on.
//
// Opened by the client, closed by the client. If it opens before anything is
// subscribed that is fine and normal: the stream simply carries keepalives
// until a subscribe arrives, which is what a client reconnecting after a drop
// does.
func (s *Server) serveLegacyStream(w http.ResponseWriter, r *http.Request) {
	session := r.Header.Get("Mcp-Session-Id")
	if session == "" {
		http.Error(w, "GET /mcp is the notification space and needs a session; "+
			"call initialize first and send the Mcp-Session-Id header it returns",
			http.StatusBadRequest)
		return
	}
	sub := s.legacy.get(session)

	// Resolve the agent the inbox subscription belongs to, and the serial to
	// start from, so nothing that happened between subscribing and connecting is
	// missed.
	agentID, since, err := s.eng.SubscribeInfo(r.Context(), sub.token)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported by this server", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	sub2, cancel := s.eng.SubscribeTracked(since)
	defer cancel()
	// subID nil: a legacy notifications/resources/updated carries only the uri.
	// There is no subscription id in 2025-11-25: that is a 2026 concept, and
	// inventing one here would put a field in the payload no client expects.
	s.pump(r, sseStream{w: w, fl: flusher}, sub2, since, nil, s.legacyWants(r, session, agentID, sub.token),
		func() (bool, bool) {
			// The legacy stream re-reads its token from the session store; a
			// stream following the board alone answers to no credential.
			tok := s.legacy.get(session).token
			if tok == "" {
				return true, true
			}
			return s.eng.StreamStanding(r.Context(), tok, "")
		},
		// NO DIGEST ON THE LEGACY TRANSPORT, and no self-wake claim either.
		//
		// The digest and the stand-down that goes with it are one mechanism:
		// the daemon stops writing to a session's socket because a subscriber
		// said it will, and that subscriber is then the only thing carrying
		// what arrived. 2025-11-25 has no place to declare it, since the
		// subscription arrives as a separate resources/subscribe after the
		// stream is already open and the stream itself carries no _meta. A
		// client here says nothing, so the daemon keeps writing to the socket
		// itself, which is exactly the behaviour this transport has always had.
		// PHILOSOPHY rule 9: designed for 2026, the legacy path unchanged.
		nil)
}

// legacyWants reads this session's subscription state fresh on every event.
//
// The agent is resolved from whichever token the session last subscribed with,
// and re-resolved when that token changes. A stream opened before any subscribe
// has no token at all, so there is nothing to resolve until one arrives: that
// is the ordering the transport explicitly allows and the captured-at-open
// version could never serve.
//
// A token that no longer authenticates resolves to no agent, which delivers
// nothing rather than delivering someone else's mail. Failing closed is the
// only safe direction here.
func (s *Server) legacyWants(r *http.Request, session, agentID, token string) wantsFunc {
	return func() (string, bool, bool) {
		sub := s.legacy.get(session)
		if sub.token != token {
			token, agentID = sub.token, ""
			if sub.token != "" {
				if id, _, err := s.eng.SubscribeInfo(r.Context(), sub.token); err == nil {
					agentID = id
				}
			}
		}
		return agentID, sub.inbox, sub.board
	}
}
