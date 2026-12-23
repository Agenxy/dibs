// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/humanask"
	"github.com/agenxy/dibs/internal/humankey"
)

type joinedAnswerAttempt struct {
	Nonce     string
	Signature string
	bearer    string
}

// The proxy only controls delivery, and both TLS hops are verified. The
// actual join listener checks every host credential, session and signature.
type joinedAnswerOutage struct {
	proxy      *httputil.ReverseProxy
	mode       string
	first      chan struct{}
	restore    chan struct{}
	reattached chan struct{}
	attempts   chan joinedAnswerAttempt
	statuses   chan int
	streams    atomic.Int32
	posts      atomic.Int32
	dropped    sync.Once
}

func newJoinedAnswerOutage(t *testing.T, origin string, upstream *http.Client, mode string) *joinedAnswerOutage {
	t.Helper()
	backend, err := url.Parse(origin)
	if err != nil {
		t.Fatal(err)
	}
	f := &joinedAnswerOutage{
		proxy: httputil.NewSingleHostReverseProxy(backend), mode: mode,
		first: make(chan struct{}), restore: make(chan struct{}), reattached: make(chan struct{}),
		attempts: make(chan joinedAnswerAttempt, 8), statuses: make(chan int, 8),
	}
	f.proxy.Transport = upstream.Transport
	f.proxy.ErrorHandler = func(http.ResponseWriter, *http.Request, error) { panic(http.ErrAbortHandler) }
	f.proxy.ModifyResponse = func(resp *http.Response) error {
		if resp.Request.URL.Path == "/api/human/answer" {
			f.statuses <- resp.StatusCode
			if f.mode == "lost" && f.posts.Load() == 1 {
				f.signalDrop()
				return io.ErrUnexpectedEOF
			}
		}
		return nil
	}
	return f
}

func (f *joinedAnswerOutage) signalDrop() { f.dropped.Do(func() { close(f.first) }) }

func (f *joinedAnswerOutage) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	switch req.URL.Path {
	case "/api/human/stream":
		if n := f.streams.Add(1); n == 1 && f.mode != "revoked" {
			ctx, cancel := context.WithCancel(req.Context())
			defer cancel()
			go func() {
				select {
				case <-f.first:
					cancel()
				case <-ctx.Done():
				}
			}()
			req = req.WithContext(ctx)
		} else if n == 2 {
			close(f.reattached)
		}
	case "/api/human/challenge":
		if f.mode == "revoked" && f.posts.Load() != 0 {
			select {
			case <-f.restore:
			case <-req.Context().Done():
				return
			}
		}
	case "/api/human/answer":
		f.answer(w, req)
		return
	}
	f.proxy.ServeHTTP(w, req)
}

func (f *joinedAnswerOutage) answer(w http.ResponseWriter, req *http.Request) {
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	req.Body = io.NopCloser(bytes.NewReader(raw))
	var attempt joinedAnswerAttempt
	if err := json.Unmarshal(raw, &attempt); err != nil {
		panic(http.ErrAbortHandler)
	}
	attempt.bearer = req.Header.Get("Authorization")
	f.attempts <- attempt
	if f.posts.Add(1) == 1 {
		switch f.mode {
		case "lost":
		case "expired":
			req.Header.Set("Authorization", "Bearer stale-fixture-session")
			f.signalDrop()
		default:
			f.signalDrop()
			panic(http.ErrAbortHandler)
		}
	} else {
		select {
		case <-f.restore:
		case <-req.Context().Done():
			return
		}
	}
	f.proxy.ServeHTTP(w, req)
}

func TestJoinedHostRetainsHumanAnswerAcrossOutage(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex"))
	fixture := hostHumanRecoveryDaemon(t)
	other := fixture.admin(t, "add", "answer-retry-other")
	backProxy := httputil.NewSingleHostReverseProxy(mustRelayURL(t, fixture.joinURL))
	backProxy.Transport = fixture.join.Transport
	backend := httptest.NewTLSServer(backProxy)
	t.Cleanup(backend.Close)
	for _, mode := range []string{"before", "lost", "already-answered", "expired", "revoked"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			outage := newJoinedAnswerOutage(t, fixture.joinURL, fixture.join, mode)
			proxy := httptest.NewTLSServer(outage)
			defer proxy.Close()
			host := "answer-retry-" + mode
			credential := fixture.admin(t, "add", host)
			var prompts atomic.Int32
			disposition := "answer"
			if mode == "expired" {
				disposition = "approve"
			}
			body := "joined answer recovery test " + mode
			r := relayRetryFixture(t, proxy, credential, func(m humanask.Message) (humanask.Answer, error) {
				if m.Body != body {
					return humanask.Answer{}, nil
				}
				prompts.Add(1)
				return humanask.Answer{Disposition: disposition, Body: "my original answer"}, nil
			})
			done := make(chan error, 1)
			go func() { done <- r.follow(ctx) }()
			defer func() {
				cancel()
				if err := <-done; err != nil && (mode != "revoked" || !errors.Is(err, errHostEnrollmentLost)) {
					t.Errorf("relay stopped unexpectedly: %v", err)
				}
			}()
			serial, token := sendJoinedRetryRequest(t, fixture, mode, body)
			waitRelayFixture(t, ctx, outage.first, "first answer outage")
			if mode == "already-answered" {
				answerJoinedRetryOnBoard(t, backend, other, serial)
			}
			if mode == "revoked" {
				fixture.admin(t, "revoke", host)
				close(outage.restore)
				select {
				case err := <-done:
					done <- err
					if !errors.Is(err, errHostEnrollmentLost) {
						t.Fatalf("revoked relay ended with %v", err)
					}
				case <-ctx.Done():
					t.Fatal("revoked host kept retrying")
				}
				if outage.posts.Load() != 1 || prompts.Load() != 1 {
					t.Fatal("revoked host resent an answer or showed a duplicate prompt")
				}
				checkJoinedRetryMail(t, fixture, token, serial, "pending", "")
				return
			}
			waitRelayFixture(t, ctx, outage.reattached, "relay stream reconnect")
			close(outage.restore)
			status := waitRelayFixture(t, ctx, outage.statuses, "first observed board response")
			if mode == "lost" || mode == "expired" {
				if mode == "lost" && status != http.StatusOK || mode == "expired" && status != http.StatusUnauthorized {
					t.Fatalf("wrong setup response HTTP%d for %s", status, mode)
				}
				status = waitRelayFixture(t, ctx, outage.statuses, "retry board response")
			}
			wantCode, wantState, wantBody := http.StatusOK, "answered", "my original answer"
			if mode == "lost" || mode == "already-answered" {
				wantCode = http.StatusConflict
			}
			if mode == "already-answered" {
				wantBody = "already decided elsewhere"
			}
			if mode == "expired" {
				wantState = "approved"
			}
			if status != wantCode {
				t.Fatalf("answer retry returned HTTP%d, want HTTP%d", status, wantCode)
			}
			checkJoinedRetryMail(t, fixture, token, serial, wantState, wantBody)
			if prompts.Load() != 1 || outage.posts.Load() != 2 {
				t.Fatalf("got %d prompts and %d answer attempts, want one prompt and two attempts",
					prompts.Load(), outage.posts.Load())
			}
			if mode == "expired" {
				first, second := <-outage.attempts, <-outage.attempts
				if first.Nonce == "" || second.Nonce == "" || first.Nonce == second.Nonce || first.bearer == second.bearer ||
					first.Signature == "" || second.Signature == "" || first.Signature == second.Signature {
					t.Fatal("privileged retry reused its challenge, signature or expired bearer")
				}
			}
		})
	}
}

func mustRelayURL(t *testing.T, address string) *url.URL {
	t.Helper()
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func relayRetryFixture(t *testing.T, proxy *httptest.Server, credential string,
	ask func(humanask.Message) (humanask.Answer, error),
) *relay {
	t.Helper()
	key := deviceKey{file: filepath.Join(t.TempDir(), "host.key")}
	pub, err := key.Create()
	if err != nil {
		t.Fatal(err)
	}
	var st relayState
	if code, err := postJSON(proxy.Client(), proxy.URL+hostHumanEnrollPath, map[string]string{hostauth.Header: credential},
		map[string]string{"public_key": pub}, &st); err != nil || code != http.StatusOK || st.Node == "" || st.Key == "" {
		t.Fatalf("join relay fixture could not enroll: HTTP%d %v", code, err)
	}
	r := newRelay(proxy.URL, st, key, ask)
	r.coordination = "fixture joined host"
	client := &http.Client{Transport: guestRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		copy := req.Clone(req.Context())
		copy.Header.Del("X-Dibs-Local")
		copy.Header.Set(hostauth.Header, credential)
		return proxy.Client().Transport.RoundTrip(copy)
	})}
	r.client, r.stream, r.retry = client, client, 30*time.Millisecond
	return r
}

func waitRelayFixture[T any](t *testing.T, ctx context.Context, ch <-chan T, stage string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-ctx.Done():
		t.Fatalf("timed out waiting for %s", stage)
		var zero T
		return zero
	}
}

func (f hostHumanDaemonFixture) tool(t *testing.T, name string, args map[string]any) map[string]any {
	t.Helper()
	var out struct {
		Result struct {
			IsError bool
			Content []struct{ Text string }
		}
	}
	code, err := postJSON(f.main, f.mainURL+"/mcp", map[string]string{"X-Dibs-Local": f.secret}, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": args},
	}, &out)
	if err != nil || code != http.StatusOK || out.Result.IsError || len(out.Result.Content) != 1 {
		t.Fatalf("fixture's hub-local %s failed: HTTP%d %v %+v", name, code, err, out.Result)
	}
	var res map[string]any
	if err := json.Unmarshal([]byte(out.Result.Content[0].Text), &res); err != nil {
		t.Fatal(err)
	}
	return res
}

func sendJoinedRetryRequest(t *testing.T, fixture hostHumanDaemonFixture, mode, body string) (float64, any) {
	t.Helper()
	reg := fixture.tool(t, "register", map[string]any{"name": "send-" + mode})
	token := reg["token"]
	fixture.tool(t, "check_in", map[string]any{"token": token})
	args := map[string]any{"token": token, "to": "human", "body": body, "type": "question"}
	if mode == "expired" {
		args["type"], args["grant"] = "request", "coordinator"
	}
	res := fixture.tool(t, "send", args)
	serial, ok := res["msg_serial"].(float64)
	if !ok || serial == 0 {
		t.Fatalf("fixture did not send a request: %v", res)
	}
	return serial, token
}

func answerJoinedRetryOnBoard(t *testing.T, board *httptest.Server, credential string, serial float64) {
	t.Helper()
	r := relayRetryFixture(t, board, credential, nil)
	var ch struct{ Node, Nonce string }
	challenge := map[string]string{"key": r.st.Key}
	if _, err := postJSON(r.client, board.URL+"/api/human/challenge", r.bearer(), challenge, &ch); err != nil {
		t.Fatal(err)
	}
	signature, err := r.key.Sign(humankey.SessionMessage(ch.Node, ch.Nonce), "answer elsewhere in the fixture")
	if err != nil {
		t.Fatal(err)
	}
	var session struct{ Session string }
	if _, err := postJSON(r.client, board.URL+"/api/human/session", r.bearer(), map[string]string{
		"key": r.st.Key, "nonce": ch.Nonce, "signature": signature,
	}, &session); err != nil || session.Session == "" {
		t.Fatalf("fixture could not open competing session: %v", err)
	}
	credentials := r.bearer()
	credentials["Authorization"] = "Bearer " + session.Session
	if code, err := postJSON(r.client, board.URL+"/api/human/answer", credentials, map[string]any{
		"serial": serial, "disposition": "answer", "body": "already decided elsewhere",
	}, nil); err != nil || code != http.StatusOK {
		t.Fatalf("fixture competing answer: HTTP%d %v", code, err)
	}
}

func checkJoinedRetryMail(
	t *testing.T, fixture hostHumanDaemonFixture, token any, serial float64, state, body string,
) {
	t.Helper()
	res := fixture.tool(t, "read_mail", map[string]any{
		"token": token, "msg_serial": serial, "include_body": true,
	})
	mail, _ := res["message"].(map[string]any)
	response, _ := mail["response"].(string)
	if mail["state"] != state || strings.TrimSpace(response) != body {
		t.Fatalf("board recorded an unexpected state or answer for %d: %v", uint64(serial), mail)
	}
}
