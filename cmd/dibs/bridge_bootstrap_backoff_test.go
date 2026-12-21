// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bufio"
	"bytes"
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

type coldRefusingTransport struct{ attempts atomic.Int64 }

func (r *coldRefusingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	r.attempts.Add(1)
	return nil, syscall.ECONNREFUSED
}

// Enter the same session worker as the real cold-opening path. Its safe
// read-only dials are counted under virtual time, not guessed from sleeps.
func TestBootstrapRecoveryBacksOffAndEndsWithSession(t *testing.T) {
	t.Setenv("DIBS_DIR", cliIPCProfile(t))
	t.Setenv("DIBS_ADDR", "http://127.0.0.1:29999")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var workers sync.WaitGroup
		var output bytes.Buffer
		transport := &coldRefusingTransport{}
		b := &bridgeBootstrap{
			ctx: ctx, client: &http.Client{Transport: transport},
			endpoint: "http://127.0.0.1:29999/mcp", secret: "test-only", streams: &workers,
			out: &syncWriter{w: bufio.NewWriter(&output)},
		}
		b.beginOffline()
		time.Sleep(20 * time.Second)
		synctest.Wait()
		if got := transport.attempts.Load(); got != 8 {
			t.Fatalf("20s recovery made %d attempts, want 8 exponentially backed-off discoveries", got)
		}
		cancel()
		workers.Wait()
		time.Sleep(20 * time.Second)
		if transport.attempts.Load() != 8 || output.Len() != 0 {
			t.Fatalf("cancelled recovery kept dialing or emitted an internal probe reply: attempts=%d stdout=%q", transport.attempts.Load(), output.String())
		}
	})
}
