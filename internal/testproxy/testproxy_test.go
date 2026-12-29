// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package testproxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// lateEnd delays only the read that finds the end of the body, which is the
// scheduling a busy machine produces by chance.
type lateEnd struct {
	io.ReadCloser
	left int64
}

func (b *lateEnd) Read(p []byte) (int, error) {
	if b.left <= 0 {
		<-time.After(100 * time.Millisecond)
	}
	n, err := b.ReadCloser.Read(p)
	b.left -= int64(n)
	return n, err
}

func TestAStreamSurvivesALateEndOfTheRequestBody(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.CopyN(io.Discard, r.Body, r.ContentLength)
		_, _ = io.WriteString(w, "first ")
		w.(http.Flusher).Flush()
		select {
		case <-time.After(400 * time.Millisecond):
			_, _ = io.WriteString(w, "last")
		case <-r.Context().Done():
		}
	}))
	defer backend.Close()
	target, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := New(target, nil)
	proxy.FlushInterval = -1
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = &lateEnd{ReadCloser: r.Body, left: r.ContentLength}
		proxy.ServeHTTP(w, r)
	}))
	defer front.Close()
	resp, err := http.Post(front.URL, "text/plain", strings.NewReader("listen")) //nolint:noctx // bounded by the backend
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if got, err := io.ReadAll(resp.Body); err != nil || string(got) != "first last" {
		t.Fatalf("the proxy cut the stream: %q, %v", got, err)
	}
}
