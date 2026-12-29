// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/agenxy/dibs/internal/procinfo"
)

type unknownDaemonTransport struct {
	mu    sync.Mutex
	fault string
	reads int
}

func (r *unknownDaemonTransport) setFault(fault string) {
	r.mu.Lock()
	r.fault = fault
	r.mu.Unlock()
}

func (r *unknownDaemonTransport) readCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reads
}

func (r *unknownDaemonTransport) RoundTrip(*http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.reads++
	fault := r.fault
	r.mu.Unlock()
	if fault == "refused" {
		return nil, syscall.ECONNREFUSED
	}
	status := http.StatusOK
	if fault == "503" {
		status = http.StatusServiceUnavailable
	}
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(
		`{"result":{"contents":[{"text":"original waiting mail"}]}}`))}, nil
}

// Exercise the real standing reader, refresh request and arrival batch under
// virtual time. No subprocess or live board participates in this timing proof.
func unknownBatchFixture(t *testing.T, companion bool) (*inboxWatcher, *inboxStream, *unknownDaemonTransport, string, []byte, *atomic.Int64) {
	t.Helper()
	home, dir := t.TempDir(), cliIPCProfile(t)
	t.Setenv("HOME", home)
	t.Setenv("DIBS_DIR", dir)
	t.Setenv("DIBS_ADDR", "http://127.0.0.1:29999")
	t.Setenv(clientTransportEnv, "local")
	previous, remote := lastClientInfo, remoteSession
	lastClientInfo, remoteSession = map[string]any{"name": "claude-code"}, false
	t.Cleanup(func() { lastClientInfo, remoteSession = previous, remote })
	for name, value := range map[string]string{"local.secret": "synthetic-private-authority", "node_id": "synthetic-board"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	parent, err := procinfo.Inspect(os.Getppid())
	if err != nil {
		t.Fatal(err)
	}
	physical := "01a10520-0000-7000-8000-000000000012"
	sidecar := filepath.Join(home, ".claude", "sessions", strconv.Itoa(parent.PID)+".json")
	if err := os.MkdirAll(filepath.Dir(sidecar), 0o700); err != nil {
		t.Fatal(err)
	}
	original, err := json.Marshal(map[string]any{"pid": parent.PID, "sessionId": physical, "procStart": procinfo.Stamp(parent.Start)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sidecar, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishPrincipalLane(dir, physical); err != nil {
		t.Fatal(err)
	}
	route, err := newBridgeRoute()
	if err != nil {
		t.Fatal(err)
	}
	where, err := credentialRouteFor(route)
	if err != nil {
		t.Fatal(err)
	}
	logical, token := physical, "synthetic-primary-token"
	if companion {
		logical, token = "synthetic-logical-companion", "synthetic-companion-token"
	}
	_, err = where.store("claude:" + physical).change(func(record *bridgeCredential) (bool, error) {
		record.Nonce, record.Agent, record.Token = "synthetic-nonce", "primary", "synthetic-primary-token"
		record.Explicit = map[string]string{fmtNonceDigest(token): "target"}
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	transport := &unknownDaemonTransport{}
	client := &http.Client{Transport: &bridgeDirectoryTransport{
		route: route, profile: where.profile, origin: where.origin, next: transport,
	}}
	proof := &nativeMailboxProof{
		route: where, physical: physical, logical: logical,
		agent: "target", token: token, pid: os.Getpid(), started: bridgeStarted(),
	}
	st := &inboxStream{key: "target", token: token, session: physical, source: wakeDigestSource{
		key: "target", token: token, session: physical, url: where.origin + "/mcp", client: client, native: proof,
	}}
	iw := &inboxWatcher{streams: map[string]*inboxStream{"target": st}, refreshSupported: true}
	writes := new(atomic.Int64)
	iw.waker = &selfWaker{
		currentFn: iw.nativeCurrent, refreshFn: iw.freshNotice,
		deliverFn: func(string) error { writes.Add(1); return nil },
	}
	if proof.standing(client) != nativeCurrent {
		t.Fatal("setup: actual native standing is not current")
	}
	return iw, st, transport, sidecar, original, writes
}

func TestSelfWakeDaemonOutageDoesNotSpendIdentityBudget(t *testing.T) {
	for _, companion := range []bool{false, true} {
		for _, fault := range []string{"refused", "503"} {
			t.Run(strconv.FormatBool(companion)+"/"+fault, func(t *testing.T) {
				iw, st, transport, _, _, writes := unknownBatchFixture(t, companion)
				synctest.Test(t, func(t *testing.T) {
					transport.setFault(fault)
					iw.queueWake(st, nil, "waiting event", iw.waker)
					<-time.After(7 * time.Minute)
					synctest.Wait()
					reads := transport.readCount()
					if reads < selfWakeUnknownLimit {
						t.Fatalf("setup: daemon fault was not exercised, reads=%d", reads)
					}
					if !iw.waker.canReach() || writes.Load() != 0 {
						t.Fatal("daemon unavailability spent the native identity surrender budget")
					}
					if reads <= selfWakeUnknownLimit {
						t.Fatal("setup: outage did not exceed the identity evaluation limit")
					}
					transport.setFault("")
					<-time.After(31 * time.Second)
					synctest.Wait()
					if writes.Load() != 1 {
						t.Fatal("daemon recovery lost or duplicated the retained arrival")
					}
				})
			})
		}
	}
}

func TestSelfWakeTenSecondSidecarRewriteKeepsArrival(t *testing.T) {
	for _, companion := range []bool{false, true} {
		t.Run(strconv.FormatBool(companion), func(t *testing.T) {
			iw, st, _, sidecar, original, writes := unknownBatchFixture(t, companion)
			synctest.Test(t, func(t *testing.T) {
				if err := os.WriteFile(sidecar, []byte(`{"sessionId":`), 0o600); err != nil {
					t.Fatal(err)
				}
				iw.queueWake(st, nil, "original waiting arrival", iw.waker)
				<-time.After(10 * time.Second)
				synctest.Wait()
				if !iw.waker.canReach() || writes.Load() != 0 {
					t.Fatal("a ten-second sidecar rewrite prematurely surrendered the native route")
				}
				if err := os.WriteFile(sidecar, original, 0o600); err != nil {
					t.Fatal(err)
				}
				<-time.After(31 * time.Second)
				synctest.Wait()
				if writes.Load() != 1 {
					t.Fatal("sidecar recovery lost or duplicated the retained arrival")
				}
			})
		})
	}
}

func TestSelfWakePermanentUnknownUsesMinuteScaleExistingBatch(t *testing.T) {
	iw, st, _, sidecar, _, writes := unknownBatchFixture(t, true)
	synctest.Test(t, func(t *testing.T) {
		if err := os.WriteFile(sidecar, []byte(`{"sessionId":`), 0o600); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		var surrenderedAt, surrenders atomic.Int64
		iw.waker.surrenderFn = func() { surrenders.Add(1); surrenderedAt.Store(int64(time.Since(start))) }
		iw.queueWake(st, nil, "original waiting arrival", iw.waker)
		<-time.After(2 * time.Minute)
		synctest.Wait()
		delay := time.Duration(surrenderedAt.Load())
		if surrenders.Load() != 1 || delay < time.Minute || delay > 2*time.Minute || writes.Load() != 0 {
			t.Fatalf("permanent unknown bound: count=%d delay=%s writes=%d", surrenders.Load(), delay, writes.Load())
		}
		iw.waker.mu.Lock()
		hasRetry := iw.waker.timer != nil
		iw.waker.mu.Unlock()
		iw.mu.Lock()
		hasBatch := iw.burst != nil
		iw.mu.Unlock()
		if hasRetry || hasBatch {
			t.Fatal("unknown surrender added or retained a retry timer")
		}
	})
}

func TestSelfWakeNewArrivalChecksEarlyWithoutResettingUnknown(t *testing.T) {
	iw, st, _, sidecar, original, writes := unknownBatchFixture(t, true)
	synctest.Test(t, func(t *testing.T) {
		if err := os.WriteFile(sidecar, []byte(`{"sessionId":`), 0o600); err != nil {
			t.Fatal(err)
		}
		iw.queueWake(st, nil, "original waiting arrival", iw.waker)
		<-time.After(40 * time.Second)
		synctest.Wait()
		iw.waker.mu.Lock()
		before := iw.waker.unknown
		iw.waker.mu.Unlock()
		if before == 0 || !iw.waker.canReach() {
			t.Fatal("setup: missing long unknown retry")
		}
		iw.queueWake(st, nil, "new arrival while still unreadable", iw.waker)
		<-time.After(201 * time.Millisecond)
		synctest.Wait()
		iw.waker.mu.Lock()
		after := iw.waker.unknown
		iw.waker.mu.Unlock()
		if after <= before || writes.Load() != 0 {
			t.Fatal("new mail reset the unknown budget or failed to trigger an early evaluation")
		}
		if err := os.WriteFile(sidecar, original, 0o600); err != nil {
			t.Fatal(err)
		}
		iw.queueWake(st, nil, "new arrival after evidence recovered", iw.waker)
		<-time.After(201 * time.Millisecond)
		synctest.Wait()
		iw.waker.mu.Lock()
		unknown, delay := iw.waker.unknown, iw.waker.rebuildDelayLocked()
		iw.waker.mu.Unlock()
		if writes.Load() != 1 || unknown != 0 || delay != selfWakeBatchWindow {
			t.Fatal("readable new arrival waited for the long retry or failed to reset pacing")
		}
		<-time.After(time.Minute)
		synctest.Wait()
		if writes.Load() != 1 {
			t.Fatal("superseded long callback duplicated the early delivery")
		}
	})
}
