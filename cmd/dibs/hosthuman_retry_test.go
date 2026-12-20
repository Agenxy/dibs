// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/humanask"
)

type transientHostSigner struct {
	fakeSigner
	failOnce bool
	calls    atomic.Int32
}

func (k *transientHostSigner) Sign(message []byte, reason string) (string, error) {
	if k.calls.Add(1) == 1 && k.failOnce {
		return "", errNotSigned
	}
	return k.fakeSigner.Sign(message, reason)
}

// The signer and HTTP protocol are controlled boundaries here. The bridge
// constructor, human worker and full relay loop are production, not setters.
func TestHostHumanWorkerSurvivesOpeningFailures(t *testing.T) {
	for _, failure := range []string{"signer", "key lookup", "session refusal", "server error"} {
		t.Run(failure, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			var enrollments, factories, posts, challenges atomic.Int32
			key := &transientHostSigner{failOnce: failure == "signer"}
			posted := make(chan struct{}, 1)
			mux := http.NewServeMux()
			mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, "data: {\"method\":\"notifications/subscriptions/acknowledged\"}\n\n")
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			})
			mux.HandleFunc("POST /api/human/host-enroll", func(w http.ResponseWriter, _ *http.Request) {
				id := fmt.Sprintf("key-%d", enrollments.Add(1))
				_ = json.NewEncoder(w).Encode(map[string]string{"key": id, "node": "retry-fixture"})
			})
			mux.HandleFunc("POST /api/human/challenge", func(w http.ResponseWriter, _ *http.Request) {
				if challenges.Add(1) == 1 && failure == "server error" {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]string{"nonce": "nonce", "node": "retry-fixture"})
			})
			mux.HandleFunc("POST /api/human/session", func(w http.ResponseWriter, r *http.Request) {
				var request struct{ Key string }
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if failure == "session refusal" && request.Key == "key-1" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]string{"session": "session"})
			})
			mux.HandleFunc("GET /api/human/stream", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				notice, _ := json.Marshal(engine.HumanNotice{Serial: 11, Type: "notify", Body: "after recovery"})
				_, _ = fmt.Fprintf(w, "data: %s\n\n", notice)
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			})
			mux.HandleFunc("POST /api/human/delivery", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			})
			credential, _, err := hostauth.New()
			if err != nil {
				t.Fatal(err)
			}
			hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get(hostauth.Header) != credential || r.Header.Get("X-Dibs-Local") != "" {
					t.Error("bridge lost its host-only credential route")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				mux.ServeHTTP(w, r)
			}))
			defer func() { cancel(); hub.Close() }()
			pinAntigravityWakeHub(t, hub, cliIPCProfile(t), credential)
			b := newWakeBridge(hub.URL, "fixture-host-marker", "retry-host", nil)
			b.humanUI.available = func(context.Context) bool { return true }
			b.humanUI.key = func() (signer, error) {
				if factories.Add(1) == 1 && failure == "key lookup" {
					return nil, errors.New("fixture device key temporarily unavailable")
				}
				return key, nil
			}
			b.humanUI.ask = func(m humanask.Message) (humanask.Answer, error) {
				if m.Serial != 11 || m.Body != "after recovery" {
					t.Errorf("wrong notice after recovery: %+v", m)
				}
				posts.Add(1)
				m.Receipt("posted")
				posted <- struct{}{}
				return humanask.Answer{}, nil
			}
			done := make(chan error, 1)
			go func() { done <- b.follow(ctx) }()
			defer func() {
				cancel()
				if err := <-done; err != nil {
					t.Errorf("bridge ended unexpectedly: %v", err)
				}
			}()
			select {
			case <-posted:
			case <-ctx.Done():
				t.Fatalf("human worker never recovered from %s: factories=%d enrollments=%d signs=%d posts=%d",
					failure, factories.Load(), enrollments.Load(), key.calls.Load(), posts.Load())
			}
			wantEnrollments := int32(2)
			if failure == "key lookup" || failure == "server error" {
				wantEnrollments = 1
			}
			if posts.Load() != 1 || enrollments.Load() != wantEnrollments {
				t.Fatalf("duplicate or missing recovery: posts=%d enrollments=%d", posts.Load(), enrollments.Load())
			}
		})
	}
}

func TestLegacyRelayStillStopsWhenPersonDeclinesSigning(t *testing.T) {
	hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"nonce": "nonce", "node": "legacy-fixture"})
	}))
	defer hub.Close()
	key := &transientHostSigner{failOnce: true}
	r := newRelay(hub.URL, relayState{Key: "legacy", Node: "legacy-fixture"}, key, nil)
	r.client = hub.Client()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	err := r.follow(ctx)
	if !errors.Is(err, errNotSigned) || ctx.Err() != nil || key.calls.Load() != 1 {
		t.Fatalf("legacy decline was retried or lost: err=%v context=%v attempts=%d", err, ctx.Err(), key.calls.Load())
	}
}
