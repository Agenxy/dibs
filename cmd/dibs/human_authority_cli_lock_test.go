// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/agenxy/dibs/internal/cliadmin"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
)

// Enter the production CLI operation with an owned local socket and profile.
// A policy refusal is not a server revocation, but must not retain our copy.
func TestCLIAdminLockRemovesLocalCopyWhenServerRefuses(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("CLI sessions use owner-authenticated local IPC")
	}
	dir := cliIPCProfile(t)
	t.Setenv("DIBS_DIR", dir)
	t.Setenv("DIBS_TRANSPORT", "local")
	if got := paths.DataDir(); got != dir {
		t.Fatalf("fixture selected a different profile: %q", got)
	}
	const secret = "fixture-secret"
	token := strings.Repeat("7a", 32)
	for name, value := range map[string]string{"local.secret": secret, cliAdminFile: token} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var called atomic.Bool
	server := newLocalTestServer(t, dir, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != cliadmin.Path {
			t.Errorf("unexpected CLI request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		called.Store(true)
		if r.Header.Get("X-Dibs-Local") != secret || r.Header.Get(cliadmin.Header) != token {
			t.Error("CLI did not present the fixture profile credentials")
		}
		http.Error(w, "E_HUMAN_AUTHORITY: fixture protection refusal", http.StatusForbidden)
	}))
	t.Setenv("DIBS_ADDR", server.URL)
	err := lockCLIAdmin()
	if !called.Load() {
		t.Fatal("fixture did not receive the production CLI DELETE")
	}
	if err == nil || !strings.Contains(err.Error(), "server did not confirm") {
		t.Errorf("CLI did not plainly report unconfirmed server revocation: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, cliAdminFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("CLI retained its local credential after refusal: %v", err)
	}
}
