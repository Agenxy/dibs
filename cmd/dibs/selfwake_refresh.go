// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/mcp"
)

type wakeDigestSource struct {
	key, token, session, url, secret string
	client                           *http.Client
	worker                           context.Context
	native                           *nativeMailboxProof
}

func (iw *inboxWatcher) markRefresh(key string) {
	iw.mu.Lock()
	iw.refreshSupported = true
	if st := iw.streams[key]; st != nil {
		st.refresh = true
	}
	iw.mu.Unlock()
	liveWake.mu.Lock()
	if st := liveWake.streams[key]; st != nil {
		st.Refresh = true
	}
	liveWake.mu.Unlock()
}

// Read all mailboxes sharing this session's ONE writer before an event write
// or a failed-delivery retry; captured event text is not current mailbox state.
// Compatibility is explicit: only a daemon advertising refresh is queried.
func (iw *inboxWatcher) freshNotice(captured string) (string, error) {
	iw.mu.Lock()
	enabled := iw.refreshSupported
	var sources []wakeDigestSource
	for _, st := range iw.streams {
		sources = append(sources, st.source)
	}
	iw.mu.Unlock()
	if !enabled {
		return captured, nil
	}
	// Every stream belongs to this bridge's daemon. One additive capability
	// proves it supports refresh for all agents, including a pre-capability
	// stream restored beside a newer one. No captured mailbox gets dropped.
	sort.Slice(sources, func(i, j int) bool { return sources[i].key < sources[j].key })
	var texts []string
	for _, source := range sources {
		text, err := source.read()
		if err != nil {
			return "", err
		} // never deliver stale text on a failed fresh read
		if text != "" {
			texts = append(texts, text)
		}
	}
	return strings.Join(texts, "\n"), nil
}

func (s wakeDigestSource) read() (string, error) {
	text, _, err := s.readOffer(nil)
	return text, err
}

// offerNotice keeps receipts LOCAL TO THIS WRITE. Several mailboxes share one
// socket writer; a failed refresh of any releases the other attempts too.
func (iw *inboxWatcher) offerNotice(captured string) (string, func(bool), error) {
	return iw.offerNoticeFor(captured, false)
}

func (iw *inboxWatcher) retryNotice(captured string) (string, func(bool), error) {
	return iw.offerNoticeFor(captured, true)
}

func (iw *inboxWatcher) offerNoticeFor(captured string, retry bool) (string, func(bool), error) {
	iw.mu.Lock()
	offers := iw.offerSupported
	batch := iw.batchSupported
	var sources []wakeDigestSource
	for _, st := range iw.streams {
		sources = append(sources, st.source)
	}
	iw.mu.Unlock()
	if !offers {
		if retry {
			return "", nil, fmt.Errorf("the daemon cannot fence a failed socket offer; surrendering without retry")
		}
		text, err := iw.freshNotice(captured)
		return text, nil, err
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].key < sources[j].key })
	if err := iw.settleRetainedOffers(sources, retry); err != nil {
		return "", nil, err
	}
	if batch && len(sources) > 0 {
		return iw.batchSocketOffer(sources, retry)
	}
	return iw.offerSources(sources, retry)
}

func (iw *inboxWatcher) offerSources(sources []wakeDigestSource, retry bool) (string, func(bool), error) {
	type receipt struct {
		source wakeDigestSource
		id     string
	}
	var receipts []receipt
	finish := func(written bool) {
		for _, r := range receipts {
			iw.rememberFailedOffer(r.source, r.id, written)
			_, _, err := r.source.readOffer(map[string]any{
				mcp.SocketOfferMetaKey:   true,
				mcp.SocketOfferIDMetaKey: r.id, mcp.SocketWrittenMetaKey: written,
			})
			if err != nil {
				slog.Debug("could not report the socket write; hook fallback remains available", "err", err)
			}
		}
	}
	var texts []string
	for _, source := range sources {
		meta := map[string]any{mcp.SocketOfferMetaKey: true}
		if retry {
			id := iw.takeFailedOffer(source.key)
			if id == "" {
				continue
			}
			meta[mcp.SocketRetryMetaKey] = id
		}
		text, id, err := source.readOffer(meta)
		if err != nil {
			return "", finish, err
		}
		if id != "" {
			receipts = append(receipts, receipt{source, id})
		}
		if text != "" {
			texts = append(texts, text)
		}
	}
	return strings.Join(texts, "\n"), finish, nil
}

func (iw *inboxWatcher) batchSocketOffer(sources []wakeDigestSource, retry bool) (string, func(bool), error) {
	// Any qualified companion in the cohort needs a verified native request
	// context. A genuine child's unqualified stream may sort first, but cannot
	// become the transport anchor and strip that authority from its peers.
	sources = nativeAnchoredSources(sources)
	var tokens []string
	for _, source := range sources {
		if source.session == sources[0].session {
			tokens = append(tokens, source.token)
		}
	}
	meta := map[string]any{mcp.SocketOfferMetaKey: true, mcp.SocketTokensMetaKey: tokens}
	if retry {
		id := iw.takeBatchFailedOffer(sources)
		if id == "" {
			return "", nil, nil
		}
		meta[mcp.SocketRetryMetaKey] = id
	}
	text, id, err := sources[0].readOffer(meta)
	finish := func(written bool) {
		if id == "" {
			return
		}
		for _, source := range sources {
			iw.rememberFailedOffer(source, id, written)
		}
		delete(meta, mcp.SocketRetryMetaKey)
		meta[mcp.SocketOfferIDMetaKey], meta[mcp.SocketWrittenMetaKey] = id, written
		if _, _, err := sources[0].readOffer(meta); err != nil {
			slog.Debug("could not settle this session's socket offer; hook fallback remains", "err", err)
		}
	}
	return text, finish, err
}

func nativeAnchoredSources(sources []wakeDigestSource) []wakeDigestSource {
	for i, source := range sources {
		if source.native != nil {
			sources[0], sources[i] = sources[i], sources[0]
			break
		}
	}
	return sources
}

func (s wakeDigestSource) readOffer(extra map[string]any) (string, string, error) {
	if standing := s.native.standing(s.client); standing != nativeCurrent {
		return "", "", standing.withheld()
	}
	meta := map[string]any{"com.dibs/token": s.token, mcp.SessionMetaKey: s.session}
	for k, v := range extra {
		meta[k] = v
	}
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": "dibs-wake-refresh", "method": "resources/read",
		"params": map[string]any{"uri": mcp.WakeDigestURI, "_meta": meta},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := s.request(ctx, body)
	if err != nil {
		return "", "", s.unavailableRefresh(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", "", s.refusedRefresh(resp.StatusCode)
	}
	var reply struct {
		Result *struct {
			Meta     map[string]any `json:"_meta"`
			Contents []struct {
				Text string `json:"text"`
			} `json:"contents"`
		} `json:"result"`
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Data    struct {
				Code string `json:"code"`
			} `json:"data"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil {
		return "", "", s.unavailableRefresh(err)
	}
	if reply.Error != nil {
		// A credential the board revoked no longer owns a notice. Do not
		// let one obsolete stream surrender the shared writer for live peers.
		if reply.Error.Data.Code == "E_BAD_TOKEN" {
			return "", "", nil
		}
		return "", "", fmt.Errorf("wake digest read: RPC %d: %s", reply.Error.Code, reply.Error.Message)
	}
	if reply.Result == nil || len(reply.Result.Contents) != 1 {
		return "", "", fmt.Errorf("wake digest read: missing digest content")
	}
	wanted, _ := extra[mcp.SocketRetryMetaKey].(string)
	if wanted != "" && reply.Result.Meta[mcp.SocketRetryMetaKey] != wanted {
		return "", "", fmt.Errorf("the daemon did not acknowledge the failed-offer fence; refusing a socket retry")
	}
	claim, _ := extra[mcp.SelfWakeReleaseMetaKey].(string)
	if claim != "" && reply.Result.Meta[mcp.SelfWakeReleaseMetaKey] != claim {
		return "", "", fmt.Errorf("the daemon did not acknowledge self-wake release; " +
			"upgrade it for immediate original-mail handoff")
	}
	id, _ := reply.Result.Meta[mcp.SocketOfferIDMetaKey].(string)
	return reply.Result.Contents[0].Text, id, nil
}

func (s wakeDigestSource) refusedRefresh(status int) error {
	err := fmt.Errorf("wake digest read: HTTP %d", status)
	if status >= http.StatusInternalServerError {
		return s.unavailableRefresh(err)
	}
	return err
}

func (s wakeDigestSource) unavailableRefresh(err error) error {
	if s.native != nil {
		// No socket write was attempted. A transient daemon/authority read
		// failure must retain the arrival, not spend its failed-write retry.
		return fmt.Errorf("%w: %w", errWakeIdentityUnknown, err)
	}
	return err
}

// An identity read may become unknown after an offer was reserved but before
// its negative settlement could authenticate. Once readable again, settle
// that exact retained offer before asking for another; otherwise its in-flight
// reservation can look like an empty digest and spend the surviving event.
func (iw *inboxWatcher) settleRetainedOffers(sources []wakeDigestSource, retry bool) error {
	for _, source := range sources {
		iw.mu.Lock()
		id := iw.failedOffers[source.key]
		iw.mu.Unlock()
		if id == "" {
			continue
		}
		_, _, err := source.readOffer(map[string]any{
			mcp.SocketOfferMetaKey: true, mcp.SocketOfferIDMetaKey: id, mcp.SocketWrittenMetaKey: false,
		})
		if err != nil {
			return err
		}
		if !retry {
			iw.mu.Lock()
			if iw.failedOffers[source.key] == id {
				delete(iw.failedOffers, source.key)
			}
			iw.mu.Unlock()
		}
	}
	return nil
}

// Follow a board moved underneath a long-lived bridge, without caching a new
// machine fact. The guarded transport refreshes credentials on each request.
func (s wakeDigestSource) request(ctx context.Context, body []byte) (*http.Response, error) {
	if s.worker != nil {
		if b, ok := s.worker.Value(backgroundCredentialContext{}).(*bridgeBootstrap); ok {
			ctx = fenceBackgroundCredential(context.WithValue(ctx, backgroundCredentialContext{}, b), s.token)
		}
	}
	client, where := s.client, s.url
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, where, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Dibs-Local", s.secret)
		if s.native != nil {
			req.Header.Set(mcp.NativeMailboxHeader, s.native.physical)
		}
		resp, err := client.Do(req)
		if attempt > 0 || !dialFailed(err) {
			return resp, err
		}
		where, client, err = rediscoverBoard(client, req.URL)
		if err != nil {
			return nil, err
		}
	}
}

func (iw *inboxWatcher) rememberFailedOffer(source wakeDigestSource, id string, written bool) {
	iw.mu.Lock()
	defer iw.mu.Unlock()
	st := iw.streams[source.key]
	if written {
		delete(iw.failedOffers, source.key)
		return
	}
	if st == nil || st.released || st.token != source.token || st.session != source.session ||
		st.source.native != source.native {
		return
	}
	if iw.failedOffers == nil {
		iw.failedOffers = map[string]string{}
	}
	iw.failedOffers[source.key] = id
}

// The batch receipt belongs to every authenticated participant, not just the
// first sorted token. Removing that member must not discard a survivor's
// original-cause fence or authorize a fresh, unrelated retry.
func (iw *inboxWatcher) takeBatchFailedOffer(sources []wakeDigestSource) string {
	var id string
	for _, source := range sources {
		if next := iw.takeFailedOffer(source.key); id == "" {
			id = next
		}
	}
	return id
}

func (iw *inboxWatcher) takeFailedOffer(key string) string {
	iw.mu.Lock()
	defer iw.mu.Unlock()
	id := iw.failedOffers[key]
	delete(iw.failedOffers, key)
	return id
}
