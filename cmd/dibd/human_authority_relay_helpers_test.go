//go:build darwin || linux

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/humankey"
)

// These enter the existing production gate/mux, not a new gate on a private
// helper. The FIFO observes an actual attempted read, even if its error would
// otherwise be hidden by a later authority refusal.
func TestHumanAuthorityRelayHelpersRefuseBeforeAnyKeyRead(t *testing.T) {
	for _, joined := range []bool{false, true} {
		for _, route := range []string{"challenge", "session", "stream", "delivery", "answer"} {
			t.Run(relayHelperMode(joined)+"/"+route, func(t *testing.T) {
				f := newAuthorityRelayFixture(t, joined)
				session := relayHelperSession(t, f)
				path := filepath.Join(f.dir, humankey.FileName)
				if joined {
					path = filepath.Join(f.dir, humankey.HostFileName)
				}
				if err := os.Rename(path, path+".fixture-original"); err != nil {
					t.Fatal("save key store:", err)
				}
				if err := syscall.Mkfifo(path, 0o600); err != nil {
					t.Fatal("install key-read observation:", err)
				}
				mux := http.NewServeMux()
				f.api.registerJoinedRoutes(mux)
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				r := relayHelperRequest(t, f, route, session).WithContext(ctx)
				w := httptest.NewRecorder()
				done := make(chan struct{})
				go func() { defer close(done); f.api.gate.wrap(mux).ServeHTTP(w, r) }()
				defer func() { cancel(); releaseAuthorityStoreReader(t, path, done) }()
				writer := awaitAuthorityStoreReader(t, path, done)
				if writer >= 0 {
					t.Error("key file was read before authority admission")
					_ = syscall.Close(writer)
				}
				select {
				case <-done:
				case <-ctx.Done():
					t.Fatal("refused handler did not finish")
				}
				var out map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
					t.Fatalf("handler returned no refusal JSON: %s %v", w.Body.String(), err)
				}
				requireRelayAuthorityRefusal(t, w.Code, out)
				if authority, ok := f.api.ledger.Session(session, f.now); !ok || authority != f.key.Authority() {
					t.Error("refused request changed its pre-existing session")
				}
				if f.eng.HumanRelays() != 0 || f.eng.HumanIdentity() != "" {
					t.Error("refused request installed a stream or minted a human")
				}
			})
		}
	}
}

func TestHumanAuthorityRelayHelpersRefusalIsNotSessionCleanup(t *testing.T) {
	for _, joined := range []bool{false, true} {
		for _, condition := range []string{"missing-key", "expired-session"} {
			for _, route := range []string{"stream", "delivery", "answer"} {
				t.Run(relayHelperMode(joined)+"/"+condition+"/"+route, func(t *testing.T) {
					f := newAuthorityRelayFixture(t, joined)
					session := relayHelperSession(t, f)
					if condition == "missing-key" {
						store := f.api.keys
						if joined {
							store = f.api.hostKeys
						}
						if removed, err := store.Remove(f.key.ID); err != nil || !removed {
							t.Fatalf("remove key setup: removed=%v err=%v", removed, err)
						}
					} else {
						// Inspect at the original time below: expiry pruning, like
						// explicit revocation, must not happen on a refused request.
						f.api.now = func() time.Time { return f.now.Add(humankey.SessionTTL + time.Second) }
					}
					method := http.MethodPost
					if route == "stream" {
						method = http.MethodGet
					}
					status, out := f.call(method, "/api/human/"+route,
						map[string]string{"Authorization": "Bearer " + session},
						map[string]any{"serial": 1, "disposition": "approve", "state": "posted"})
					requireRelayAuthorityRefusal(t, status, out)
					if authority, ok := f.api.ledger.Session(session, f.now); !ok || authority != f.key.Authority() {
						t.Error("protection refusal revoked or pruned the old session")
					}
				})
			}
		}
	}
}

func relayHelperMode(joined bool) string {
	if joined {
		return "joined"
	}
	return "legacy"
}

func relayHelperSession(t *testing.T, f *authorityRelayFixture) string {
	t.Helper()
	session, err := f.api.ledger.Open(f.key.Authority(), f.now)
	if err != nil || session == "" {
		t.Fatal("session setup:", err)
	}
	if authority, ok := f.api.ledger.Session(session, f.now); !ok || authority != f.key.Authority() {
		t.Fatal("setup session is not retained")
	}
	return session
}

func relayHelperRequest(t *testing.T, f *authorityRelayFixture, route, session string) *http.Request {
	t.Helper()
	method := http.MethodPost
	if route == "stream" {
		method = http.MethodGet
	}
	body, err := json.Marshal(map[string]any{
		"key": f.key.ID, "nonce": "fixture-nonce", "signature": "fixture-signature",
		"serial": 1, "disposition": "approve", "state": "posted",
	})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(method, "https://fixture/api/human/"+route, strings.NewReader(string(body)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+session)
	if f.host != "" {
		r.Header.Set(hostauth.Header, f.host)
	}
	return r
}
