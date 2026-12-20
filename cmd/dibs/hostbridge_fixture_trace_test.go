// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/engine"
)

// Observe the actual attachOnce transport, not a replacement attach algorithm.
// No headers, request bodies, credential values or stream contents are retained.
// Each stage says where the remaining fixture budget went; err is published by
// closing done, so waiters and cleanup read the same result without consuming it.
type joinedBridgeAttempt struct {
	stage   *engine.RequestStageTrace
	stop    context.CancelFunc
	done    chan struct{}
	err     error
	host    string
	started time.Time
}

type joinedFixtureTransport struct {
	next  http.RoundTripper
	stage *engine.RequestStageTrace
}

func (t joinedFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	ctx := engine.WithRequestStageTrace(r.Context(), t.stage)
	engine.MarkRequestStage(ctx, "listen transport entered")
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn:           func(string) { engine.MarkRequestStage(ctx, "listen acquiring connection") },
		ConnectStart:      func(string, string) { engine.MarkRequestStage(ctx, "listen dialing connection") },
		ConnectDone:       func(string, string, error) { engine.MarkRequestStage(ctx, "listen dial completed") },
		TLSHandshakeStart: func() { engine.MarkRequestStage(ctx, "listen TLS handshake") },
		TLSHandshakeDone: func(tls.ConnectionState, error) {
			engine.MarkRequestStage(ctx, "listen TLS handshake completed")
		},
		GotConn: func(httptrace.GotConnInfo) { engine.MarkRequestStage(ctx, "listen connection acquired") },
		WroteRequest: func(httptrace.WroteRequestInfo) {
			engine.MarkRequestStage(ctx, "listen awaiting response headers")
		},
	})
	resp, err := t.next.RoundTrip(r.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	engine.MarkRequestStage(ctx, "listen response headers received")
	resp.Body = &joinedFixtureBody{ReadCloser: resp.Body, ctx: ctx}
	return resp, nil
}

type joinedFixtureBody struct {
	io.ReadCloser
	ctx context.Context
}

func (b *joinedFixtureBody) Read(p []byte) (int, error) {
	engine.MarkRequestStage(b.ctx, "listen awaiting response body bytes")
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		engine.MarkRequestStage(b.ctx, "listen response body bytes received")
	}
	if err != nil {
		engine.MarkRequestStage(b.ctx, "listen response body ended")
	}
	return n, err
}

func newJoinedBridgeAttempt(
	parent context.Context, b *wakeBridge, stage *engine.RequestStageTrace,
) *joinedBridgeAttempt {
	ctx, stop := context.WithCancel(parent)
	ctx = engine.WithRequestStageTrace(ctx, stage)
	// hub.Client() can also be b.client; copy the client rather than change
	// another lane's transport. The underlying TLS transport is unchanged.
	client := *b.streams
	next := client.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	client.Transport = joinedFixtureTransport{next: next, stage: stage}
	b.streams = &client
	a := &joinedBridgeAttempt{
		stage: stage, stop: stop, done: make(chan struct{}), host: b.host, started: time.Now(),
	}
	engine.MarkRequestStage(ctx, "attach goroutine pending")
	go func() {
		engine.MarkRequestStage(ctx, "attach listen construction and dispatch")
		a.err = b.attachOnce(ctx)
		close(a.done)
	}()
	return a
}

func (a *joinedBridgeAttempt) diagnostic() string {
	state := "pending"
	select {
	case <-a.done:
		state = fmt.Sprintf("returned err=%v", a.err)
	default:
	}
	return fmt.Sprintf("attach=%s total=%s %s", state,
		time.Since(a.started).Round(time.Millisecond), a.stage)
}

func awaitJoinedBridge(ctx context.Context, eng *engine.Engine, a *joinedBridgeAttempt) error {
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		for _, bridge := range eng.HostBridges() {
			if bridge.Host == a.host {
				return nil
			}
		}
		select {
		case <-a.done:
			return fmt.Errorf("setup: joined host bridge ended before attaching: %s", a.diagnostic())
		case <-ctx.Done():
			return fmt.Errorf("setup: joined host bridge did not attach: %w; %s", ctx.Err(), a.diagnostic())
		case <-tick.C:
		}
	}
}

// These controls enter through attachOnce itself. A string formatter fed a
// synthetic stage would not prove that a stalled real stream records one.
func TestJoinedBridgeFixtureReportsActualHTTPRefusal(t *testing.T) {
	hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "fixture unavailable", http.StatusServiceUnavailable)
	}))
	defer hub.Close()
	eng := archivedCodexWakeEngine(t, "unrelated-host")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	b := newWakeBridge(hub.URL, "fixture-key-not-secret", "fixture-host", nil)
	b.streams = hub.Client()
	a := newJoinedBridgeAttempt(ctx, b, &engine.RequestStageTrace{})
	defer func() { a.stop(); <-a.done }()
	err := awaitJoinedBridge(ctx, eng, a)
	for _, want := range []string{"HTTP 503: fixture unavailable", "attach=returned", "listen response body"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("actual HTTP refusal lost %q: %v", want, err)
		}
	}
}

func TestJoinedWakeStreamDistinguishesCleanEOFAndTruncation(t *testing.T) {
	const acknowledgement = "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/subscriptions/acknowledged\"}\n\n"
	for _, truncated := range []bool{false, true} {
		name := "clean EOF"
		var want error
		length := len(acknowledgement)
		if truncated {
			name, want = "truncated", io.ErrUnexpectedEOF
			length++
		}
		t.Run(name, func(t *testing.T) {
			hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					t.Error("setup: hub could not read the listen request:", err)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Content-Length", fmt.Sprint(length))
				_, _ = io.WriteString(w, acknowledgement)
			}))
			defer hub.Close()
			b := newWakeBridge(hub.URL, "fixture-key-not-secret", "fixture-host", nil)
			b.streams = hub.Client()
			ctx, stop := context.WithTimeout(t.Context(), 2*time.Second)
			defer stop()
			if err := b.attachOnce(ctx); !errors.Is(err, want) {
				t.Fatalf("attach returned %v, want %v", err, want)
			}
		})
	}
}

func TestJoinedBridgeFixtureReportsPendingTransportStage(t *testing.T) {
	for _, phase := range []string{"headers", "body"} {
		t.Run(phase, func(t *testing.T) {
			release := make(chan struct{})
			hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					return
				}
				if phase == "body" {
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(http.StatusOK)
					w.(http.Flusher).Flush()
				}
				select {
				case <-r.Context().Done():
				case <-release:
				}
			}))
			defer hub.Close()
			defer close(release)
			eng := archivedCodexWakeEngine(t, "unrelated-host")
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			b := newWakeBridge(hub.URL, "fixture-key-not-secret", "fixture-host", nil)
			b.streams = hub.Client()
			a := newJoinedBridgeAttempt(ctx, b, &engine.RequestStageTrace{})
			defer func() { a.stop(); <-a.done }()
			want := "listen awaiting response headers"
			if phase == "body" {
				want = "listen awaiting response body bytes"
			}
			// Assert the fault reached its intended stage before testing the
			// deadline diagnostic. A slow TLS setup is not a stalled SSE read.
			for !strings.Contains(a.stage.String(), want) {
				select {
				case <-ctx.Done():
					t.Fatalf("setup: fault never reached %q: %s", want, a.diagnostic())
				case <-time.After(time.Millisecond):
				}
			}
			wait, stopWait := context.WithTimeout(ctx, 25*time.Millisecond)
			defer stopWait()
			err := awaitJoinedBridge(wait, eng, a)
			for _, text := range []string{"deadline exceeded", "attach=pending", want} {
				if err == nil || !strings.Contains(err.Error(), text) {
					t.Fatalf("real stalled %s lost %q: %v", phase, text, err)
				}
			}
		})
	}
}
