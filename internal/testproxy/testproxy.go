// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// Package testproxy keeps reverse proxies in fixtures from cutting off the
// streams they carry.
//
// After sending a request body, net/http's transport reads it once more to see
// its end. A server closes that body as soon as its handler starts answering.
// A backend that answers quickly can therefore make the last read fail, and
// the transport then drops the connection, with the answer still streaming on
// it. The client sees an unexpected EOF that the product did not cause.
package testproxy

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
)

// New forwards to target through base, or the default transport when base is nil.
func New(target *url.URL, base http.RoundTripper) *httputil.ReverseProxy {
	if base == nil {
		base = http.DefaultTransport
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = ownedBody{base}
	return proxy
}

// ownedBody sends a copy of the body, which no incoming connection can close.
type ownedBody struct{ base http.RoundTripper }

func (o ownedBody) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body == nil || req.Body == http.NoBody {
		return o.base.RoundTrip(req)
	}
	raw, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil {
		return nil, err
	}
	req = req.Clone(req.Context())
	req.Body, req.ContentLength = io.NopCloser(bytes.NewReader(raw)), int64(len(raw))
	return o.base.RoundTrip(req)
}
