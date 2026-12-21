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
	"sync"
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
	ctx      context.Context
	client   *http.Client
	endpoint string
	secret   string
	out      *syncWriter
	streams  *sync.WaitGroup
	mu       sync.Mutex
	offline  bool
	running  bool
	opening  []byte
}

type bootstrapFallback struct{ error }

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

func (b *bridgeBootstrap) forward(req *http.Request, line []byte, saw func([]byte, []byte)) {
	b.mu.Lock()
	if method := methodOf(line); method == "server/discover" || method == "initialize" {
		b.opening = bytes.Clone(line)
	}
	offline := b.offline
	b.mu.Unlock()
	if offline {
		if reply, ok := mcp.BootstrapReply(line); ok {
			b.writeBootstrap(line, reply)
		} else if reply := boardStartingReply(line); reply != nil {
			b.out.line(reply)
		}
		return
	}
	forwardWith(b.client, req, line, b.out, saw, b.exchange)
}

func (b *bridgeBootstrap) writeBootstrap(line, reply []byte) {
	if reply == nil {
		return
	}
	if claudeChannel {
		reply = withChannelCapability(line, reply)
	}
	b.out.line(reply)
}

// The deadline is for discovery only. A timeout after any HTTP response is
// returned is NOT a fallback: the ordinary reply reader preserves that error.
func (b *bridgeBootstrap) exchange(client *http.Client, req *http.Request, line []byte) (*http.Response, error) {
	if !startupRequest(line) {
		resp, err := doWithRestartGrace(client, req, line)
		if dialFailed(err) && bootstrapAllowed() {
			b.beginOffline()
		}
		return resp, err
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
			} else if changed {
				b.out.line(toolsChangedNote)
			}
			return
		}
		if delay < 5*time.Second {
			delay = min(delay*2, 5*time.Second)
		}
	}
}

func (b *bridgeBootstrap) probe() (bool, error) {
	b.mu.Lock()
	line := bytes.Clone(b.opening)
	b.mu.Unlock()
	if len(line) == 0 {
		line = []byte(bootstrapProbe)
	}
	var req map[string]any
	if err := json.Unmarshal(line, &req); err != nil {
		return false, err
	}
	req["id"] = "dibs-bootstrap" // never forwarded to stdout
	if _, err := b.readProbe(req); err != nil {
		return false, err
	}
	var params map[string]any
	if p, ok := req["params"].(map[string]any); ok {
		params = map[string]any{"_meta": p["_meta"]}
	}
	req["method"], req["params"] = "tools/list", params
	result, err := b.readProbe(req)
	if err != nil {
		return false, err
	}
	tools, ok := result["tools"].([]any)
	if !ok {
		return false, errors.New("board recovery tools/list has no catalog")
	}
	return result["nextCursor"] != nil || mcp.FingerprintTools(tools) != mcp.ToolsFingerprint(), nil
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
