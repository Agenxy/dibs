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
	proxy.Transport = knownEnd{base}
	return proxy
}

// knownEnd reports the end of a body from its stated length, without going back
// to the incoming connection for it. Uploads still stream as they arrive. A
// body without a stated length is passed on unchanged.
type knownEnd struct{ base http.RoundTripper }

func (k knownEnd) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body == nil || req.ContentLength <= 0 {
		return k.base.RoundTrip(req)
	}
	body := req.Body
	req = req.Clone(req.Context())
	req.Body = struct {
		io.Reader
		io.Closer
	}{io.LimitReader(body, req.ContentLength), body}
	return k.base.RoundTrip(req)
}
