// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/humankey"
)

// This preserves an existing OFF-mode property, not a new-rule refusal proof.
// Each real HTTP gate/mux handler reaches an owned FIFO in place of its store.
// A successful nonblocking writer open proves that its file reader has arrived;
// holding that descriptor open with no bytes then delays the read until EOF.
// An ordinary check_in must still cross the single writer while the read waits.
// The joined setup separately verifies its actual TLS transport/host issuance.
func TestHumanAuthorityOffRelayStoreReadsDoNotBlockWriter(t *testing.T) {
	for _, store := range []string{"password", "legacy-key", "joined-key"} {
		t.Run(store, func(t *testing.T) {
			isolateAuthorityContractHome(t)
			var h *relayHarness
			if store == "joined-key" {
				h = joinedHumanHarness(t)
				enrollHostHuman(t, h)
			} else {
				h = newRelayHarness(t, noHubHumanScreen{t: t})
				h.enroll()
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			registration, err := h.eng.Do(ctx, &core.Op{
				Kind: core.OpRegister,
				Name: "authority-store-progress", Nonce: "authority-store-progress-fixture-nonce",
			})
			cancel()
			if err != nil {
				t.Fatal("setup coordination actor:", err)
			}
			token, ok := registration["token"].(string)
			if !ok || token == "" {
				t.Fatal("setup registration returned no token")
			}
			file, request := authorityStoreRequest(t, h, store)
			gate := newAuthGate(h.secret, filepath.Join(h.dir, "admin.hash"), "127.0.0.1:4777")
			gate.hostCredentials = h.eng
			mux := http.NewServeMux()
			registerHumanAPI(mux, h.eng, gate, h.dir)
			w := delayAuthorityStoreRead(t, gate.wrap(mux), request, filepath.Join(h.dir, file), func() error {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				_, err := h.eng.Do(ctx, &core.Op{Kind: core.OpAckBoard, Token: token, MailboxPage: true})
				return err
			})
			want := http.StatusUnauthorized
			if store == "password" {
				want = http.StatusForbidden // releasing the empty read means no admin hash
			}
			var out map[string]any
			err = json.Unmarshal(w.Body.Bytes(), &out)
			hint, _ := out["hint"].(string)
			if err != nil || w.Code != want || hint == "" {
				t.Fatalf("released store read did not finish at its legacy refusal: HTTP%d, JSON error %v", w.Code, err)
			}
		})
	}
}

func authorityStoreRequest(t *testing.T, h *relayHarness, store string) (string, *http.Request) {
	t.Helper()
	file, path := humankey.FileName, "challenge"
	if store == "joined-key" {
		file = humankey.HostFileName
	}
	if store == "password" {
		file, path = "admin.hash", "enroll"
	}
	body, err := json.Marshal(map[string]string{"key": h.key, "public_key": h.pub})
	if err != nil {
		t.Fatal(err)
	}
	// httptest supplies TLS state, not a forged HostPrincipal. The real gate
	// authenticates the same credential already used by the TLS setup above.
	r := httptest.NewRequest(http.MethodPost, "https://fixture"+humanPrefix+path, strings.NewReader(string(body)))
	r.Header.Set("Content-Type", "application/json")
	if store == "password" {
		r.Header.Set("X-Dibs-Admin", "correct horse")
	}
	if h.host != "" {
		r.Header.Set(hostauth.Header, h.host)
	}
	return file, r
}

func delayAuthorityStoreRead(t *testing.T, handler http.Handler, r *http.Request, path string, progress func() error) *httptest.ResponseRecorder {
	t.Helper()
	if err := os.Rename(path, path+".fixture-original"); err != nil {
		t.Fatal("save regular store:", err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal("install delayed store:", err)
	}
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); handler.ServeHTTP(w, r) }()
	// Even a setup failure releases a late reader before engine cleanup.
	defer releaseAuthorityStoreReader(t, path, done)
	writer := awaitAuthorityStoreReader(t, path, done)
	if writer < 0 {
		t.Fatal("HTTP handler never reached the delayed authority store")
	}
	defer func() { _ = syscall.Close(writer) }()
	err := progress()
	select {
	case <-done:
		t.Error("store read finished before its FIFO writer released EOF")
	default:
	}
	if err != nil {
		t.Error("ordinary check_in could not progress while authority store I/O waited:", err)
	}
	// The deferred close releases EOF before the cleanup waits for completion.
	return w
}

func awaitAuthorityStoreReader(t *testing.T, path string, done <-chan struct{}) int {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err == nil {
			return fd
		}
		if !errors.Is(err, syscall.ENXIO) {
			t.Error("observe delayed store reader:", err)
			return -1
		}
		select {
		case <-done:
			return -1
		case <-deadline.C:
			return -1
		case <-tick.C:
		}
	}
}

func releaseAuthorityStoreReader(t *testing.T, path string, done <-chan struct{}) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return
		case <-deadline.C:
			t.Error("delayed authority-store handler did not finish after release")
			return
		case <-tick.C:
			// A reader may have reached open after setup timed out. Repeated
			// nonblocking opens/EOF releases also cover that failure cleanup.
			fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_NONBLOCK, 0)
			if err == nil {
				_ = syscall.Close(fd)
			}
		}
	}
}
