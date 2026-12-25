// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
)

// A short, private profile is a kernel requirement on macOS, not a shortened
// timeout or a bypass of the production transport's ownership checks.
func cliIPCProfile(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dibs-ipc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

type localTestServer struct {
	*httptest.Server
	ipc       *fixtureIPC
	once      sync.Once
	mu        sync.Mutex
	callbacks sync.WaitGroup
	closing   bool
}

// Browser/TCP and native IPC exercise the same fixture handler, like dibd.
// Closing the fixture closes both, so outage tests still test a real outage.
func newLocalTestServer(t *testing.T, dir string, handler http.Handler) *localTestServer {
	t.Helper()
	result := &localTestServer{}
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result.mu.Lock()
		if result.closing {
			result.mu.Unlock()
			// Preserve outage semantics for a request dispatched between
			// the admission fence and connection closure: never send an
			// empty success for a handler we did not run.
			panic(http.ErrAbortHandler)
		}
		result.callbacks.Add(1)
		result.mu.Unlock()
		defer result.callbacks.Done()
		handler.ServeHTTP(w, r)
	})
	result.Server = httptest.NewServer(wrapped)
	result.ipc = startFixtureIPC(t, dir, wrapped)
	t.Cleanup(result.Close)
	return result
}

// fixtureIPC owns the listener as well as its server. http.Server.Close closes
// only listeners Serve has already tracked, and Serve runs in a goroutine: a
// fixture closed before that goroutine is scheduled would leave the endpoint
// accepting, and the next Listen on the directory would refuse it as live.
type fixtureIPC struct {
	srv *http.Server
	ln  net.Listener
}

func (f *fixtureIPC) Close() {
	_ = f.srv.Close()
	_ = f.ln.Close()
}

func startFixtureIPC(t *testing.T, dir string, handler http.Handler) *fixtureIPC {
	t.Helper()
	if localtransport.Supported() {
		ln, err := localtransport.Listen(dir)
		if err != nil {
			t.Fatal(err)
		}
		ipc := &fixtureIPC{ln: ln, srv: &http.Server{Handler: handler, ConnContext: localtransport.ConnContext, ReadHeaderTimeout: time.Second}}
		go func() { _ = ipc.srv.Serve(ln) }()
		t.Cleanup(ipc.Close)
		return ipc
	}
	return nil
}

func (s *localTestServer) Close() {
	s.once.Do(func() {
		// Close stops connections, not HTTP callbacks. Fence new admissions
		// before waiting, so Add cannot race a zero-count Wait, then join
		// callbacks before t.Cleanup releases their evidence mapping.
		s.mu.Lock()
		s.closing = true
		s.mu.Unlock()
		if s.ipc != nil {
			s.ipc.Close()
		}
		s.Server.Close()
		s.callbacks.Wait()
	})
}

// The release gate for 0.0.47 failed on this ordering. Never calling Serve is
// its deterministic form: the goroutine has simply not run yet.
func TestFixtureIPCCloseBeforeServeReleasesEndpoint(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("no local transport on this platform")
	}
	dir := cliIPCProfile(t)
	ln, err := localtransport.Listen(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	(&fixtureIPC{srv: &http.Server{ReadHeaderTimeout: time.Second}, ln: ln}).Close()
	next, err := localtransport.Listen(dir)
	if err != nil {
		t.Fatalf("closed fixture still holds its endpoint: %v", err)
	}
	_ = next.Close()
}
