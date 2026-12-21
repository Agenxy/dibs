// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/bridgeoutage"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/mcp"
	"github.com/agenxy/dibs/internal/notify"
	"github.com/agenxy/dibs/internal/paths"
)

type outageFakeTimer struct {
	clock   *outageFakeClock
	due     time.Duration
	fn      func()
	stopped bool
}

func (timer *outageFakeTimer) Stop() bool {
	timer.clock.mu.Lock()
	defer timer.clock.mu.Unlock()
	was := timer.stopped
	timer.stopped = true
	return !was
}

type outageFakeClock struct {
	mu                sync.Mutex
	awake, continuous time.Duration
	network           bool
	timers            []*outageFakeTimer
}

func (clock *outageFakeClock) sample() (bridgeoutage.Sample, error) {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return bridgeoutage.Sample{Awake: clock.awake, Continuous: clock.continuous, Valid: true}, nil
}

func (clock *outageFakeClock) connected() bool {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return clock.network
}

func (clock *outageFakeClock) after(d time.Duration, fn func()) outageTimer {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	timer := &outageFakeTimer{clock: clock, due: clock.continuous + d, fn: fn}
	clock.timers = append(clock.timers, timer)
	return timer
}

func (clock *outageFakeClock) advance(awake, sleep time.Duration) {
	clock.mu.Lock()
	clock.awake += awake
	clock.continuous += awake + sleep
	var due []*outageFakeTimer
	for _, timer := range clock.timers {
		if !timer.stopped && timer.due <= clock.continuous {
			timer.stopped = true
			due = append(due, timer)
		}
	}
	clock.mu.Unlock()
	for _, timer := range due {
		timer.fn() // actual production deadline callback, with a fresh OS sample
	}
}

func (clock *outageFakeClock) pending(d time.Duration) bool {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	for _, timer := range clock.timers {
		if !timer.stopped && timer.due-clock.continuous == d {
			return true
		}
	}
	return false
}

func (clock *outageFakeClock) created() int {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return len(clock.timers)
}

func (clock *outageFakeClock) setNetwork(up bool) {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	clock.network = up
}

func outageEventually(t *testing.T, what string, ready func() bool) {
	t.Helper()
	deadline := time.NewTimer(7 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		if ready() {
			return
		}
		select {
		case <-deadline.C:
			t.Fatal("production outage path did not reach", what)
		case <-tick.C:
		}
	}
}

type outageFollowFixture struct {
	clock    *outageFakeClock
	mode     atomic.Int32 // 0=503,1=ACK,2=legacy,3=wrong ACK,4=no ACK,5=403
	requests atomic.Int32
	posts    atomic.Int32
	removals atomic.Int32
	streams  chan chan string
	ended    chan struct{}
	cancel   context.CancelFunc
	err      error
	dir      string
	start    func()
}

func outageFollow(t *testing.T, mode int32, setup ...func(*wakeBridge)) *outageFollowFixture {
	t.Helper()
	if !localtransport.Supported() {
		t.Skip("Unix joined-profile private receipt contract")
	}
	f := &outageFollowFixture{clock: &outageFakeClock{network: true}, streams: make(chan chan string, 8), ended: make(chan struct{})}
	f.mode.Store(mode)
	const host = "synthetic-outage-host"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.requests.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/mcp" {
			t.Error("outage code sent an independent probe", r.Method, r.URL.Path)
			w.WriteHeader(404)
			return
		}
		mode := f.mode.Load()
		if mode == 0 || mode == 5 {
			status := http.StatusServiceUnavailable
			if mode == 5 {
				status = http.StatusForbidden
			}
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if mode != 4 {
			meta := map[string]any{mcp.HostMetaKey: host}
			if mode != 2 {
				meta[mcp.WakeKeepaliveMetaKey] = 25000
			}
			if mode == 3 {
				meta[mcp.HostMetaKey] = "different-host"
			}
			frame := map[string]any{"method": "notifications/subscriptions/acknowledged", "params": map[string]any{
				"notifications": map[string]any{"resourceSubscriptions": []string{mcp.WakeURI}}, "_meta": meta,
			}}
			body, _ := json.Marshal(frame)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", body)
		}
		w.(http.Flusher).Flush()
		commands := make(chan string, 1)
		select {
		case f.streams <- commands:
		case <-r.Context().Done():
			return
		}
		for {
			select {
			case <-r.Context().Done():
				return
			case command := <-commands:
				if command == "drop" {
					return
				}
				_, _ = fmt.Fprint(w, ": keepalive\n\n")
				w.(http.Flusher).Flush()
			}
		}
	}))
	t.Cleanup(server.Close)
	home := t.TempDir()
	dir := filepath.Join(home, ".dibs")
	f.dir = dir
	for _, path := range []string{home, dir} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string][]byte{
		paths.JoinedHostMode: []byte("joined\n"),
		"trusted-certs.pem":  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("DIBS_DIR", dir)
	t.Setenv("DIBS_ADDR", server.URL)
	t.Setenv(boardPeerEnv, "")
	b := newWakeBridge(server.URL, "synthetic-only-header", host, nil)
	b.streams, b.client = server.Client(), server.Client() // real TLS verification, no insecure bypass
	b.humanUI = nil                                        // human mail UI is not under test
	b.outageInputs = &bridgeOutageInputs{
		clocks: f.clock.sample, network: f.clock.connected, after: f.clock.after,
		post: func(ctx context.Context, _ string, receipt notify.DeliveryReceipt) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			f.posts.Add(1)
			receipt(notify.ReceiptData{State: "posted"})
			return nil
		},
		remove: func(string) notify.Cleanup {
			f.removals.Add(1)
			return notify.Cleanup{State: "requested", BestEffort: true}
		},
	}
	for _, configure := range setup {
		configure(b)
	}
	f.start = func() {
		ctx, cancel := context.WithCancel(context.Background())
		f.cancel, f.ended = cancel, make(chan struct{})
		go func() { f.err = b.follow(ctx); close(f.ended) }()
	}
	f.start()
	t.Cleanup(func() {
		f.cancel()
		select {
		case <-f.ended:
		case <-time.After(5 * time.Second):
			t.Error("fixture bridge did not stop")
		}
	})
	return f
}

func (f *outageFollowFixture) stop(t *testing.T) {
	t.Helper()
	f.cancel()
	select {
	case <-f.ended:
	case <-time.After(5 * time.Second):
		t.Fatal("fixture bridge failed to stop")
	}
}

func (f *outageFollowFixture) stream(t *testing.T) chan string {
	t.Helper()
	select {
	case commands := <-f.streams:
		return commands
	case <-time.After(7 * time.Second):
		t.Fatal("verified production subscription did not open")
		return nil
	}
}

func (f *outageFollowFixture) confirmActivity(t *testing.T, commands chan string) {
	t.Helper()
	before := f.clock.created()
	commands <- "keepalive"
	commands <- "keepalive"
	// Registering a watchdog is before the monitor's state observation. Two
	// ordered frames guarantee that the first observation completed, without
	// reaching into or replacing the production policy to synchronize a probe.
	outageEventually(t, "ordered stream activity completed", func() bool { return f.clock.created() >= before+2 })
}

func TestProductionFollowRecordsOneOutageAttemptWithoutPolling(t *testing.T) {
	f := outageFollow(t, 0)
	outageEventually(t, "failed-attach grace", func() bool { return f.clock.pending(bridgeoutage.Grace) })
	f.clock.advance(bridgeoutage.Grace-time.Second, 0)
	if f.posts.Load() != 0 {
		t.Fatal("early outage post")
	}
	f.clock.advance(time.Second, 0)
	outageEventually(t, "one post", func() bool { return f.posts.Load() == 1 })
	f.clock.advance(6*time.Hour, 0)
	if f.posts.Load() != 1 || f.removals.Load() != 0 {
		t.Fatal("repeat post or invented recovery")
	}
}

func TestProductionQuietLegacyHubAndExplicitRefusalStayQuiet(t *testing.T) {
	for _, mode := range []int32{2, 5} {
		t.Run(fmt.Sprint(mode), func(t *testing.T) {
			f := outageFollow(t, mode)
			if mode == 2 {
				f.stream(t)
				outageEventually(t, "legacy ACK cancels speculative watchdog", func() bool {
					return !f.clock.pending(outageStreamSilence)
				})
			} else {
				select {
				case <-f.ended:
				case <-time.After(5 * time.Second):
					t.Fatal("explicit refusal was retried")
				}
			}
			f.clock.advance(12*time.Hour, 0)
			if f.posts.Load() != 0 || f.requests.Load() != 1 {
				t.Fatal("legacy stream or explicit refusal caused a watchdog reconnect/post", f.posts.Load(), f.requests.Load())
			}
		})
	}
}

func TestProductionPromisedStreamBlackholeUsesExistingReconnect(t *testing.T) {
	f := outageFollow(t, 1)
	f.stream(t)
	outageEventually(t, "promised ACK activity deadline", func() bool {
		return f.clock.created() >= 2 && f.clock.pending(outageStreamSilence)
	})
	f.mode.Store(0)
	f.clock.advance(outageStreamSilence, 0)
	outageEventually(t, "blackhole became observed loss", func() bool { return f.clock.pending(bridgeoutage.Grace) })
	if f.posts.Load() != 0 {
		t.Fatal("blackhole detection skipped the five-minute grace")
	}
	f.clock.advance(bridgeoutage.Grace, 0)
	outageEventually(t, "post after observed failure grace", func() bool { return f.posts.Load() == 1 })
}

func TestProductionPreAckStallUsesExistingReconnect(t *testing.T) {
	f := outageFollow(t, 4)
	_ = f.stream(t) // headers arrived, but the hub never acknowledged this listen
	outageEventually(t, "initial acknowledgement watchdog", func() bool { return f.clock.pending(outageStreamSilence) })
	f.mode.Store(0)
	f.clock.advance(outageStreamSilence, 0)
	outageEventually(t, "stalled listen became observed loss", func() bool { return f.clock.pending(bridgeoutage.Grace) })
	f.clock.advance(bridgeoutage.Grace-time.Second, 0)
	if f.posts.Load() != 0 {
		t.Fatal("a pre-ACK stall bypassed outage grace")
	}
	f.clock.advance(time.Second, 0)
	outageEventually(t, "one pre-ACK outage attempt", func() bool { return f.posts.Load() == 1 })
}

type outageTLSObservation struct {
	base     http.RoundTripper
	failures *atomic.Int32
}

func (o outageTLSObservation) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := o.base.RoundTrip(r)
	if err != nil {
		o.failures.Add(1)
	}
	return response, err
}

func TestProductionWrongTrustCannotBecomeAnOutageNotice(t *testing.T) {
	var failures atomic.Int32
	f := outageFollow(t, 1, func(b *wakeBridge) {
		transport := b.streams.Transport.(*http.Transport).Clone()
		transport.TLSClientConfig = transport.TLSClientConfig.Clone()
		transport.TLSClientConfig.RootCAs = x509.NewCertPool() // verified TLS, deliberately no trusted CA
		b.streams = &http.Client{Transport: outageTLSObservation{transport, &failures}}
		t.Cleanup(transport.CloseIdleConnections)
	})
	for attempt := int32(1); attempt <= 2; attempt++ {
		outageEventually(t, "actual TLS refusal and detached watchdog", func() bool {
			return failures.Load() >= attempt && !f.clock.pending(outageStreamSilence)
		})
		f.clock.advance(time.Hour, 0)
		if f.posts.Load() != 0 || f.clock.pending(bridgeoutage.Grace) {
			t.Fatal("trust repair became an elapsed connection-loss verdict")
		}
	}
	if f.requests.Load() != 0 {
		t.Fatal("wrong trust reached the application handler")
	}
}

func TestProductionOfflineAndSleepCannotSpendOutageGrace(t *testing.T) {
	for _, interruption := range []string{"offline", "sleep"} {
		t.Run(interruption, func(t *testing.T) {
			f := outageFollow(t, 0)
			outageEventually(t, "initial failure", func() bool { return f.clock.pending(bridgeoutage.Grace) })
			f.clock.advance(4*time.Minute, 0)
			if interruption == "offline" {
				f.clock.setNetwork(false)
				f.clock.advance(10*time.Hour, 0)
			} else {
				f.clock.advance(0, 10*time.Hour)
			}
			if f.posts.Load() != 0 {
				t.Fatal("offline/sleep posted as hub failure")
			}
			f.clock.setNetwork(true)
			outageEventually(t, "fresh post-interruption failure grace", func() bool {
				return f.clock.pending(bridgeoutage.Grace)
			})
			f.clock.advance(bridgeoutage.Grace-time.Second, 0)
			if f.posts.Load() != 0 {
				t.Fatal("old pre-interruption duration was inherited")
			}
			f.clock.advance(time.Second, 0)
			outageEventually(t, "post only after new five-minute interval", func() bool { return f.posts.Load() == 1 })
		})
	}
}

func TestProductionInvalidAckCannotEraseAnExistingOutage(t *testing.T) {
	f := outageFollow(t, 0)
	outageEventually(t, "initial grace", func() bool { return f.clock.pending(bridgeoutage.Grace) })
	f.clock.advance(4*time.Minute, 0)
	f.mode.Store(3)
	f.stream(t)
	f.clock.advance(time.Minute, 0)
	outageEventually(t, "invalid ACK did not confirm recovery", func() bool { return f.posts.Load() == 1 })
}

func TestProductionProfileSwitchEndsOldMonitorWithoutWritingNewProfile(t *testing.T) {
	f := outageFollow(t, 0)
	outageEventually(t, "initial grace", func() bool { return f.clock.pending(bridgeoutage.Grace) })
	if err := os.Remove(filepath.Join(f.dir, paths.JoinedHostMode)); err != nil {
		t.Fatal(err)
	}
	f.clock.advance(bridgeoutage.Grace, 0)
	if f.posts.Load() != 0 {
		t.Fatal("old monitor posted after profile switch")
	}
	if _, err := os.Lstat(filepath.Join(f.dir, bridgeoutage.StateFile)); !os.IsNotExist(err) {
		t.Fatal("old monitor wrote a receipt into switched profile", err)
	}
}

func TestProductionFlappingCoalescesUntilFiveStableHealthyMinutes(t *testing.T) {
	f := outageFollow(t, 0)
	outageEventually(t, "first grace", func() bool { return f.clock.pending(bridgeoutage.Grace) })
	f.clock.advance(bridgeoutage.Grace, 0)
	outageEventually(t, "first notice", func() bool { return f.posts.Load() == 1 })
	f.mode.Store(1)
	commands := f.stream(t)
	f.confirmActivity(t, commands)
	f.clock.advance(time.Second, 0)
	f.mode.Store(0)
	before := f.requests.Load()
	commands <- "drop"
	outageEventually(t, "flap loss reached existing reconnect", func() bool { return f.requests.Load() > before })
	f.clock.advance(6*time.Minute, 0)
	if f.posts.Load() != 1 || f.removals.Load() != 0 {
		t.Fatal("one-second recovery cleared or reposted the episode")
	}
	f.mode.Store(1)
	commands = f.stream(t)
	f.confirmActivity(t, commands)
	for step := range 12 {
		f.clock.advance(25*time.Second, 0)
		f.confirmActivity(t, commands)
		if step < 11 && f.removals.Load() != 0 {
			t.Fatal("stable recovery cleared the latch before five awake minutes")
		}
	}
	outageEventually(t, "silent stable-recovery cleanup", func() bool { return f.removals.Load() == 1 })
	if f.posts.Load() != 1 {
		t.Fatal("recovery posted a second banner")
	}
	f.mode.Store(0)
	commands <- "drop"
	outageEventually(t, "later independent episode", func() bool { return f.clock.pending(bridgeoutage.Grace) })
	f.clock.advance(bridgeoutage.Grace, 0)
	outageEventually(t, "second independent notice", func() bool { return f.posts.Load() == 2 })
}

func TestProductionRestartKeepsAttemptAndCancellationNeverPosts(t *testing.T) {
	for _, attempted := range []bool{false, true} {
		t.Run(fmt.Sprint(attempted), func(t *testing.T) {
			f := outageFollow(t, 0)
			outageEventually(t, "initial loss", func() bool { return f.clock.pending(bridgeoutage.Grace) })
			if attempted {
				f.clock.advance(bridgeoutage.Grace, 0)
				outageEventually(t, "attempt before restart", func() bool { return f.posts.Load() == 1 })
			}
			f.stop(t)
			before := f.posts.Load()
			f.clock.advance(10*time.Hour, 0)
			if f.posts.Load() != before {
				t.Fatal("intentional cancellation posted a notice")
			}
			if attempted {
				requests := f.requests.Load()
				f.start()
				outageEventually(t, "new monitor lifetime observed failures", func() bool {
					return f.requests.Load() >= requests+2
				})
				f.clock.advance(10*time.Hour, 0)
				if f.posts.Load() != 1 {
					t.Fatal("restarted monitor repeated the attempted outage")
				}
			}
		})
	}
}
