// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/hostauth"
)

func TestJoinedHostProfileRefreshesAndFailsClosed(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(clientTransportEnv, "https")
	if err := os.WriteFile(filepath.Join(dir, "local.secret"), []byte("legacy-fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	next := func(url string) *http.Request {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Dibs-Local", "a long-lived bridge's marker")
		return req
	}
	req := next("https://hub.example/mcp")
	if err := refreshCoordinationCredential(req, dir); err != nil || req.Header.Get("X-Dibs-Local") != "legacy-fixture" {
		t.Fatalf("legacy profile did not use its local secret: %v", err)
	}
	for _, hexDigit := range []string{"a", "b"} {
		key := hostauth.Prefix + strings.Repeat(hexDigit, 64)
		if err := importHostCredential(dir, strings.NewReader(key)); err != nil {
			t.Fatal(err)
		}
		req = next("https://hub.example/mcp")
		if err := refreshCoordinationCredential(req, dir); err != nil ||
			req.Header.Get(hostauth.Header) != key || req.Header.Get("X-Dibs-Local") != "" {
			t.Fatal("joined profile did not reload only its current host credential")
		}
	}
	if err := refreshCoordinationCredential(next("http://hub.example/mcp"), dir); err == nil {
		t.Fatal("joined host credential accepted a plaintext target")
	}
	if err := os.Remove(filepath.Join(dir, hostauth.File)); err != nil {
		t.Fatal(err)
	}
	if err := refreshCoordinationCredential(next("https://hub.example/mcp"), dir); err == nil {
		t.Fatal("missing host credential fell back to a copied local secret")
	}
}
