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

// Enter through the REAL host-bridge attachment, not a hand-started relay.
// Only the GUI and key hardware are replaced; no notifier can touch a screen.
func TestHostBridgeAttachesHumanNoticesAutomatically(t *testing.T) {
	for _, available := range []bool{true, false} {
		t.Run(fmt.Sprintf("GUI=%t", available), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			profile := cliIPCProfile(t)
			credential, _, err := hostauth.New()
			if err != nil {
				t.Fatal(err)
			}
			wakeAttached := make(chan struct{})
			humanAttached := make(chan struct{})
			availabilityChecked := make(chan struct{})
			shown := make(chan humanask.Message, 2)
			answered := make(chan map[string]any, 2)
			var enrolled atomic.Int32
			mux := http.NewServeMux()
			mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, "data: {\"method\":\"notifications/subscriptions/acknowledged\"}\n\n")
				w.(http.Flusher).Flush()
				close(wakeAttached)
				<-r.Context().Done()
			})
			mux.HandleFunc("POST /api/human/host-enroll", func(w http.ResponseWriter, _ *http.Request) {
				enrolled.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]string{"key": "fixture-key", "node": "fixture-node"})
			})
			mux.HandleFunc("POST /api/human/challenge", func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]string{"nonce": "fixture-nonce", "node": "fixture-node"})
			})
			mux.HandleFunc("POST /api/human/session", func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]string{"session": "fixture-session"})
			})
			mux.HandleFunc("GET /api/human/stream", func(w http.ResponseWriter, r *http.Request) {
				close(humanAttached)
				w.Header().Set("Content-Type", "text/event-stream")
				n := engine.HumanNotice{Serial: 7, Type: "request", From: "sender", Body: "full request", Grant: "coordinator"}
				b, _ := json.Marshal(n)
				_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			})
			mux.HandleFunc("POST /api/human/answer", func(w http.ResponseWriter, r *http.Request) {
				var a map[string]any
				if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
					t.Error(err)
				}
				answered <- a
				_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
			})
			hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get(hostauth.Header) != credential || r.Header.Get("X-Dibs-Local") != "" || r.Header.Get("X-Dibs-Admin") != "" {
					t.Error("host bridge did not exclusively use its existing host credential")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				mux.ServeHTTP(w, r)
			}))
			defer func() { cancel(); hub.Close() }()
			pinAntigravityWakeHub(t, hub, profile, credential)
			b := newWakeBridge(hub.URL, "joined-host-profile", "fixture-host", nil)
			key := &fakeSigner{}
			if b.humanUI == nil {
				t.Fatal("production constructor omitted human presentation")
			}
			b.humanUI.available = func(context.Context) bool { close(availabilityChecked); return available }
			b.humanUI.key = func() (signer, error) { return key, nil }
			b.humanUI.ask = func(m humanask.Message) (humanask.Answer, error) {
				shown <- m
				return humanask.Answer{Disposition: "approve", Body: "one click"}, nil
			}
			done := make(chan error, 1)
			go func() { done <- b.attachOnce(ctx) }()
			defer func() {
				cancel()
				if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
					t.Errorf("fixture wake stream ended unexpectedly: %v", err)
				}
			}()
			select {
			case <-wakeAttached:
			case <-ctx.Done():
				t.Fatal("wake attachment did not start")
			}
			if !available {
				select {
				case <-availabilityChecked:
				case <-ctx.Done():
					t.Fatal("host bridge never checked GUI availability")
				}
				cancel()
				select {
				case <-humanAttached:
					t.Fatal("headless host attached a human presenter")
				default:
				}
				if enrolled.Load() != 0 {
					t.Fatal("headless host enrolled a key")
				}
				return
			}
			select {
			case <-humanAttached:
			case <-ctx.Done():
				t.Fatal("real host-bridge attach never attached the human-notice stream")
			}
			select {
			case m := <-shown:
				if m.Serial != 7 || m.Body != "full request" || m.Grant != "coordinator" {
					t.Fatalf("lost notice fields: %+v", m)
				}
			case <-ctx.Done():
				t.Fatal("notice did not reach the shared presenter")
			}
			select {
			case a := <-answered:
				if a["signature"] != "sig" || a["nonce"] != "fixture-nonce" || a["disposition"] != "approve" {
					t.Fatalf("grant approval lost its signature: %v", a)
				}
			case <-ctx.Done():
				t.Fatal("presenter answer did not reach the board")
			}
			if enrolled.Load() != 1 {
				t.Fatalf("enrolled %d times, want once", enrolled.Load())
			}
		})
	}
}
