// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
)

type nativeAuthorityPeerFixture struct {
	*authorityRelayFixture
	verifications atomic.Int32
}

// The connection uses the actual owner-authenticated Unix transport and kernel
// audit-token plumbing. Code identity is deliberately replaced by a counter
// that accepts this test process. This is not installed-notifier, independent
// helper/seat, cross-UID or code-identity qualification.
func newNativeAuthorityPeerFixture(t *testing.T) *nativeAuthorityPeerFixture {
	t.Helper()
	f := &nativeAuthorityPeerFixture{authorityRelayFixture: newAuthorityRelayFixture(t, false)}
	mux := http.NewServeMux()
	gate := newAuthGate(f.secret, f.api.gate.adminHashPath, "127.0.0.1:4777")
	native := registerNativeHumanAPI(mux, f.eng, f.api)
	native.verify = func(_ context.Context, audit []byte) error {
		f.verifications.Add(1)
		if len(audit) != 32 {
			return errors.New("fixture native request lost its kernel audit token")
		}
		return nil
	}
	// A setup observation, not the route under assertion. It proves that this
	// listener supplies real kernel evidence before native handlers are tested.
	mux.HandleFunc("GET /api/human/native/fixture-peer-evidence", func(w http.ResponseWriter, r *http.Request) {
		humanJSON(w, http.StatusOK, map[string]bool{
			"local": localtransport.IsLocal(r.Context()),
			"audit": len(localtransport.PeerAuditToken(r.Context())) == 32,
		})
	})
	// Use the existing native-fixture short-path convention: t.TempDir may
	// exceed the kernel's Unix socket path limit on macOS.
	dir, err := os.MkdirTemp("", "dibs-auth-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	listener, err := localtransport.Listen(dir)
	if err != nil {
		t.Fatal("setup native fixture listener:", err)
	}
	server := &http.Server{
		Handler: gate.wrap(mux), ReadHeaderTimeout: 5 * time.Second,
		ConnContext: localtransport.ConnContext,
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		if err := <-done; err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Error("native fixture server stopped unexpectedly:", err)
		}
	})
	f.client = &http.Client{
		Transport: localtransport.RoundTripper(dir, localtransport.Local, nil),
		Timeout:   5 * time.Second,
	}
	t.Cleanup(f.client.CloseIdleConnections)
	f.url = "https://127.0.0.1:1"
	status, evidence := f.call(http.MethodGet, "/api/human/native/fixture-peer-evidence", nil, nil)
	if status != http.StatusOK || evidence["local"] != true || evidence["audit"] != true ||
		f.verifications.Load() != 0 {
		t.Fatal("setup did not establish the owner socket and kernel audit evidence")
	}
	return f
}

func TestHumanAuthorityProtectedNativePeerRefusesBeforeVerifierAndEffects(t *testing.T) {
	for _, path := range []string{"message", "answer", "media", "upload", "devices", "devices/list", "devices/revoke"} {
		t.Run(path, func(t *testing.T) {
			f := newNativeAuthorityPeerFixture(t)
			if f.eng.HumanIdentity() != "" {
				t.Fatal("setup already has an acting human identity")
			}
			session, err := f.api.ledger.Open(f.key.Authority(), f.now)
			if err != nil || session == "" {
				t.Fatal("setup legacy session was not opened")
			}
			if owner, ok := f.api.ledger.Session(session, f.now); !ok || owner != f.key.Authority() {
				t.Fatal("setup legacy session is not current before the request")
			}
			_, newPublicKey := authorityRelayKey(t)
			body := map[string]any{
				"node": f.eng.NodeID(), "serial": 1, "action": "answer", "text": "fixture reply",
				"index": 0, "name": "fixture.txt", "mime": "text/plain",
				"data":   base64.StdEncoding.EncodeToString([]byte("fixture upload")),
				"key_id": f.key.ID, "public_key": newPublicKey, "label": "fixture legacy device",
				"transcript_digest": strings.Repeat("a", 64),
			}
			before := authorityContractFiles(t, f.dir)
			status, out := f.call(http.MethodPost, "/api/human/native/"+path, nil, body)
			requireRelayAuthorityRefusal(t, status, out)
			if f.verifications.Load() != 0 {
				t.Error("protected legacy native request ran peer code-identity verification before admission")
			}
			if !reflect.DeepEqual(before, authorityContractFiles(t, f.dir)) {
				t.Error("protected native request changed authority files")
			}
			if owner, ok := f.api.ledger.Session(session, f.now); !ok || owner != f.key.Authority() {
				t.Error("protected native refusal revoked the pre-existing legacy session")
			}
			if f.eng.HumanIdentity() != "" {
				t.Error("protected native refusal lazily created a human identity")
			}
		})
	}
}
