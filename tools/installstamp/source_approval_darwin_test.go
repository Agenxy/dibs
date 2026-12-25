// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
)

func (f *sourceRollbackFixture) approveAndWait(t *testing.T) {
	t.Helper()
	if pin, found, err := paths.PinnedService(); err != nil || !found || pin.Dir != f.board {
		t.Fatalf("approval cannot start the correct board without its pin: %+v %v %v", pin, found, err)
	}
	// This is the OS approval event at the substituted native boundary. It can
	// start only a still-registered pending service; no CLI command is issued.
	req, err := http.NewRequestWithContext(f.ctx, http.MethodPost, f.server.URL+"/approve", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Fixture-Key", f.secret)
	response, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatal("approval did not find a pending registered service:", response.StatusCode)
	}
	client := &http.Client{Transport: localtransport.RoundTripper(f.board, localtransport.Local,
		&http.Transport{DisableKeepAlives: true}), Timeout: time.Second}
	defer client.CloseIdleConnections()
	secret, err := os.ReadFile(filepath.Join(f.board, "local.secret"))
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); {
		req, err := http.NewRequestWithContext(f.ctx, http.MethodGet, "http://"+f.addr+"/api/board", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Dibs-Local", strings.TrimSpace(string(secret)))
		response, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the mock OS did not start its approved daemon within 20s")
}
