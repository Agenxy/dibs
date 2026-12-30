// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/agenxy/dibs/internal/mcp"
	"github.com/agenxy/dibs/internal/paths"
)

const bootstrapDeadline = 5 * time.Second

const bootstrapProbe = `{"jsonrpc":"2.0","id":"dibs-bootstrap","method":"server/discover",` +
	`"params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`

// A local catalog keeps the harness connected, not the board. Only read-only
// discovery is retried in the background; no failed tool call is retained.
type bridgeBootstrap struct {
	ctx             context.Context
	client          *http.Client
	endpoint        string
	secret          string
	out             *syncWriter
	streams         *sync.WaitGroup
	watcher         *inboxWatcher
	managed         bool
	route           *bridgeRoute
	mu              sync.Mutex
	offline         bool
	running         bool
	opening         []byte
	managedHandoffs map[string]string
	managedRoutes   sync.Map // digest to the verified route that issued the token
	managedCatalog  bool

	wakeClient        *http.Client
	recoverSavedWake  bool
	savedWakeChecking atomic.Bool
	savedWakeMu       sync.Mutex // let a verified call retry after an in-flight startup probe
}

type bootstrapFallback struct{ error }

func (b *bridgeBootstrap) workerContext() context.Context {
	if b.managed {
		return context.WithValue(b.ctx, backgroundCredentialContext{}, b)
	}
	return b.ctx
}

func (b *bridgeBootstrap) restoreOpening() {
	if carried, ok := carriedState(); ok && carried.BootstrapOpening != "" {
		b.opening = []byte(carried.BootstrapOpening)
		b.beginOffline()
		slog.Info("restored offline board discovery after bridge upgrade")
	}
}

func (b *bridgeBootstrap) handoffOpening() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.offline {
		return ""
	}
	if len(b.opening) == 0 {
		return bootstrapProbe
	}
	return string(b.opening)
}

func (b *bridgeBootstrap) publishPrincipalLane(route *bridgeRoute) {
	if scope := nativeClaudeCredentialScope(); scope != "" {
		profile, _, err := route.current(false)
		if err != nil {
			slog.Debug("managed Claude credentials unavailable for selected board profile")
			return
		}
		if err := publishPrincipalLane(profile.dir, strings.TrimPrefix(scope, "claude:")); err != nil {
			slog.Debug("managed Claude credential lane could not be published")
		}
	}
}

type managedCatalogContext struct{}

func (b *bridgeBootstrap) savedManagedCredential(scope string) (string, bridgeCredential, bridgeCredentialRoute) {
	if !b.managed || b.route == nil {
		return "", bridgeCredential{}, bridgeCredentialRoute{}
	}
	if scope == "" {
		return "", bridgeCredential{}, bridgeCredentialRoute{}
	}
	where, err := credentialRouteFor(b.route)
	if err != nil {
		return "", bridgeCredential{}, bridgeCredentialRoute{}
	}
	store := where.store(scope)
	record, err := store.change(nil)
	if err != nil || record.Agent == "" || record.Transport != where.activation() {
		return "", bridgeCredential{}, bridgeCredentialRoute{}
	}
	return store.key, record, where
}

func (b *bridgeBootstrap) exposesManagedCatalog() bool {
	if !b.managed || b.route == nil {
		return false
	}
	scope := nativeClaudeCredentialScope()
	if scope == "" {
		return false
	}
	where, err := credentialRouteFor(b.route)
	if err != nil {
		return false
	}
	return ownPrincipalLane(where.profile.dir, strings.TrimPrefix(scope, "claude:"))
}

func (b *bridgeBootstrap) prepareRequest(line []byte, stampMissing chan<- struct{}) ([]byte, *http.Request, error) {
	if methodOf(line) == mcp.NativeMailboxMethod {
		b.out.line(credentialRefusal(line, "native mailbox confirmation is private to the managed bridge",
			"use the normal Dibs tools; only a completed verified native lifecycle can qualify this route"))
		return nil, nil, nil
	}
	if b.managed {
		b.publishPrincipalLane(b.route)
	}
	line, custody, refusal := b.prepareBridgeCredential(line)
	if refusal != nil {
		b.out.line(refusal)
		return nil, nil, nil
	}
	var statedNonce bool
	line = enrichRegisterWithCustody(enrichBridgeProcessWithCompletion(line, stampMissing), &statedNonce,
		custody != nil && custody.lifecycle, custody != nil && custody.secondary)
	if b.managed && startupRequest(line) {
		b.publishPrincipalLane(b.route)
	}
	if answeredLocally(line, b.out) {
		return nil, nil, nil
	}
	req, err := bridgePostRequest(b.endpoint, b.secret, line, statedNonce)
	if err != nil {
		return nil, nil, err
	}
	if custody != nil && custody.route.profile.joined {
		custody.joinedCache = &b.route.joined
	}
	req = configureCredentialRequest(req, custody)
	if b.releaseRecoveryWatch(line, req) {
		return nil, nil, nil
	}
	return line, req, nil
}

func (b *bridgeBootstrap) forward(req *http.Request, line []byte, saw func([]byte, []byte)) {
	method := methodOf(line)
	view := managedOpeningMethod(method) && b.exposesManagedCatalog()
	b.mu.Lock()
	if method == "server/discover" || method == "initialize" {
		b.opening = bytes.Clone(line)
	}
	offline := b.offline
	b.mu.Unlock()
	if offline {
		if reply, ok := mcp.BootstrapReply(line); ok {
			b.writeBootstrap(line, reply, saw, view)
		} else if reply := boardStartingReply(line); reply != nil {
			b.out.line(reply)
		}
		return
	}
	if view {
		req = req.WithContext(context.WithValue(req.Context(), managedCatalogContext{}, true))
	}
	if method == "tools/list" {
		b.managedCatalog = view
	}
	if call := credentialCallFrom(req); call != nil {
		saw = b.observeNativeMailbox(call, saw)
		if call.lifecycle {
			saw = b.observeManagedLifecycle(call, saw)
		}
	}
	forwardWith(b.client, req, line, b.out, saw, b.exchange)
}

func (b *bridgeBootstrap) observeManagedLifecycle(
	call *bridgeCredentialCall, next func([]byte, []byte),
) func([]byte, []byte) {
	return func(sent, reply []byte) {
		token := agentTokenIn(reply)
		if token != "" {
			record, err := b.reconcileCredentialRotation(*call)
			if err == nil && record.Token != "" && record.Token != token && record.Agent == agentIDIn(reply) {
				token = record.Token
				reply = observeRotatedCredential(reply, token)
			}
		}
		b.rememberManagedHandoff(call.store.key, token, call.route)
		if !b.managedCatalog && token != "" && b.exposesManagedCatalog() {
			b.managedCatalog = true
			b.out.line(toolsChangedNote)
		}
		if next != nil {
			next(sent, reply)
		}
	}
}

func (b *bridgeBootstrap) writeBootstrap(line, reply []byte, saw func([]byte, []byte), view bool) {
	if reply == nil {
		return
	}
	if view {
		reply = managedOpeningReply(methodOf(line), reply)
	}
	written := reply
	if claudeChannel {
		written = withChannelCapability(line, written)
	}
	if b.out.writeLine(written) == nil && saw != nil {
		saw(line, reply)
	}
}

// The deadline is for discovery only. A timeout after any HTTP response is
// returned is NOT a fallback: the ordinary reply reader preserves that error.
func (b *bridgeBootstrap) exchange(client *http.Client, req *http.Request, line []byte) (*http.Response, error) {
	if !startupRequest(line) {
		// An established/inline caller did not receive provisional opening
		// metadata. Preserve its ordinary retry and immediate next-call recovery.
		return doWithRestartGrace(client, req, line)
	}
	ctx, cancel := context.WithTimeout(req.Context(), bootstrapDeadline)
	resp, err := client.Do(req.WithContext(ctx))
	if err != nil {
		cancel()
		if bootstrapUnavailable(err) && bootstrapAllowed() {
			b.beginOffline()
			return nil, &bootstrapFallback{err}
		}
		return nil, err
	}
	resp.Body = &bootstrapBody{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

type bootstrapBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *bootstrapBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

func bootstrapUnavailable(err error) bool {
	return dialFailed(err) || errors.Is(err, context.DeadlineExceeded)
}

func bootstrapAllowed() bool {
	selected, err := paths.SelectDir(false)
	if err != nil {
		return false
	}
	service, err := serviceProfile(selected.Dir)
	return err == nil && !service // a service has a different, restricted catalog
}

func (b *bridgeBootstrap) beginOffline() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.offline = true
	if b.running || b.ctx.Err() != nil {
		return
	}
	b.running = true
	b.streams.Add(1)
	go func() {
		defer b.streams.Done()
		b.recover()
	}()
}

// Back off while absent, and stop with the pipe/session. A specific refusal
// ends probing and restores direct forwarding so the next call reports it.
func (b *bridgeBootstrap) recover() {
	delay := 150 * time.Millisecond
	for {
		select {
		case <-b.ctx.Done():
			return
		case <-time.After(delay):
		}
		changed, err := b.probe()
		if b.ctx.Err() != nil {
			return
		}
		if err == nil || !bootstrapUnavailable(err) {
			b.mu.Lock()
			b.offline, b.running = false, false
			b.mu.Unlock()
			if err != nil {
				slog.Warn("Dibs board recovery was refused; the next call reports its error", "err", err)
			} else {
				changed.announce(b.out)
			}
			return
		}
		if delay < 5*time.Second {
			delay = min(delay*2, 5*time.Second)
		}
	}
}

type bootstrapChanges struct{ tools, resources bool }

func (c bootstrapChanges) announce(out *syncWriter) {
	if c.tools {
		out.line(toolsChangedNote)
	}
	if c.resources {
		out.line([]byte(`{"jsonrpc":"2.0","method":"notifications/resources/list_changed"}`))
	}
}

func (b *bridgeBootstrap) probe() (bootstrapChanges, error) {
	b.mu.Lock()
	line := bytes.Clone(b.opening)
	b.mu.Unlock()
	if len(line) == 0 {
		line = []byte(bootstrapProbe)
	}
	// The opening was captured before offline tools/list. Report the exact
	// catalog written since then, even if the harness makes no later call.
	line = enrichBridgeProcess(line)
	var req map[string]any
	if err := json.Unmarshal(line, &req); err != nil {
		return bootstrapChanges{}, err
	}
	req["id"] = "dibs-bootstrap" // never forwarded to stdout
	if _, err := b.readProbe(req); err != nil {
		return bootstrapChanges{}, err
	}
	var params map[string]any
	if p, ok := req["params"].(map[string]any); ok {
		params = map[string]any{"_meta": p["_meta"]}
	}
	req["method"], req["params"] = "tools/list", params
	tools, err := b.probeCatalog(req, "tools/list", "tools", mcp.ToolsFingerprint())
	if err != nil {
		return bootstrapChanges{}, err
	}
	resources, err := b.probeCatalog(req, "resources/list", "resources", mcp.ResourcesFingerprint())
	return bootstrapChanges{tools: tools, resources: resources}, err
}

func (b *bridgeBootstrap) probeCatalog(req map[string]any, method, field, compiled string) (bool, error) {
	req["method"] = method
	result, err := b.readProbe(req)
	if err != nil {
		return false, err
	}
	rows, ok := result[field].([]any)
	if !ok {
		return false, errors.New("board recovery " + method + " has no catalog")
	}
	return result["nextCursor"] != nil || mcp.FingerprintTools(rows) != compiled, nil
}

func (b *bridgeBootstrap) readProbe(message map[string]any) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(b.ctx, bootstrapDeadline)
	defer cancel()
	line, err := json.Marshal(message)
	if err != nil {
		return nil, err
	}
	req, err := bridgePostRequest(b.endpoint, b.secret, line, false)
	if err != nil {
		return nil, err
	}
	// Refresh address and trust together, not a remembered TCP destination.
	where, client, err := rediscoverBoard(b.client, req.URL)
	if err != nil {
		return nil, err
	}
	req, err = bridgePostRequest(where, b.secret, line, false)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var reply struct {
		ID     string         `json:"id"`
		Error  any            `json:"error"`
		Result map[string]any `json:"result"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&reply); err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK || reply.ID != "dibs-bootstrap" || reply.Error != nil || reply.Result == nil {
		return nil, errors.New("the board refused recovery discovery; retry a call to read its specific refusal")
	}
	return reply.Result, nil
}

func boardStartingReply(line []byte) []byte {
	if string(idOf(line)) == "null" {
		return nil
	}
	reply, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": idOf(line), "error": map[string]any{
		"code": -32000, "message": "the Dibs board is starting or not answering",
		"data": map[string]any{"hint": "retry this call after the board returns; this call was not sent, queued or applied"},
	}})
	return reply
}

// Only the request loop and in-place upgrade access this map. Remember a
// managed token even when publishing its recovery record failed, so that a
// failed store can never cause a credential to be copied into exec state.
func (b *bridgeBootstrap) rememberManagedHandoff(ref, token string, route bridgeCredentialRoute) {
	if ref == "" || token == "" {
		return
	}
	if b.managedHandoffs == nil {
		b.managedHandoffs = map[string]string{}
	}
	digest := fmtNonceDigest(token)
	b.managedHandoffs[digest] = ref
	b.managedRoutes.Store(digest, route)
}
