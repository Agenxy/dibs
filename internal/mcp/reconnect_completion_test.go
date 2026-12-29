// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/harnessenv"
)

// The request stops waiting before its one admitted retry completes. Repeated
// real discoveries reuse its reservation; release completes it without any
// further request from the idle bridge.
func TestReconnectCompletionOutlivesWaitButDoesNotDuplicate(t *testing.T) {
	srv, eng, s := newServerWithEngine(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	open := func() { once.Do(func() { close(release) }) }
	t.Cleanup(open)
	var calls atomic.Int32
	s.bridges.batchProbe = func(ctx context.Context, bridges []harnessenv.BridgeIncarnation) ([]harnessenv.BridgeObservation, error) {
		n := calls.Add(1)
		if n == 1 {
			return nil, os.ErrDeadlineExceeded
		}
		if n > 2 {
			return nil, os.ErrInvalid
		} // make a duplicate fail the count, not panic in the fixture
		close(entered)
		select {
		case <-release:
			out := make([]harnessenv.BridgeObservation, len(bridges))
			for i := range out {
				out[i].Present = true
			}
			return out, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	started := time.Now()
	result(t, rpc(t, srv, "2026-07-28", "server/discover", reconnectParams(s, 8300)), "bounded discovery")
	if elapsed := time.Since(started); elapsed > 1800*time.Millisecond {
		t.Fatalf("request paid for its daemon-owned retry: %s", elapsed)
	}
	select {
	case <-entered:
	default:
		t.Fatal("setup: retry was never entered")
	}
	for range 8 {
		result(t, rpc(t, srv, "2026-07-28", "server/discover", reconnectParams(s, 8300)), "join admitted observation")
	}
	s.bridges.mu.Lock()
	reserved := len(s.bridges.entries)
	s.bridges.mu.Unlock()
	if calls.Load() != 2 || reserved != 1 {
		t.Fatalf("duplicate completion workers: scans=%d reservations=%d", calls.Load(), reserved)
	}
	open()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	deadline := time.After(time.Second)
	for {
		s.bridges.mu.Lock()
		finished := len(s.bridges.entries) == 0 && len(s.bridges.seen) == 1
		s.bridges.mu.Unlock()
		if finished {
			break
		}
		select {
		case <-deadline:
			t.Fatal("released completion needed another model call")
		case <-tick.C:
		}
	}
	if _, err := eng.Board(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("completion spawned %d probes", calls.Load())
	}
}

func TestReconnectCompletionIsJoinedBeforeDaemonDone(t *testing.T) {
	srv, cancel := newServer(t)
	s := srv.Config.Handler.(*Server)
	entered, cancelled, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	finish := make(chan struct{})
	var once sync.Once
	open := func() { once.Do(func() { close(finish) }) }
	t.Cleanup(open)
	s.bridges.batchProbe = func(ctx context.Context, _ []harnessenv.BridgeIncarnation) ([]harnessenv.BridgeObservation, error) {
		close(entered)
		<-ctx.Done()
		close(cancelled)
		<-finish
		close(returned)
		return nil, ctx.Err()
	}
	result(t, rpc(t, srv, "2026-07-28", "server/discover", reconnectParams(s, 8400)), "wait expires")
	select {
	case <-entered:
	default:
		t.Fatal("setup: native observation was never entered")
	}
	started := time.Now()
	cancel()
	select {
	case <-cancelled:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("daemon did not cancel its observation")
	}
	select {
	case <-s.eng.Done():
		t.Fatal("daemon Done preceded completion of its admitted observer")
	case <-time.After(20 * time.Millisecond):
	}
	open()
	select {
	case <-s.eng.Done():
	case <-time.After(500 * time.Millisecond):
		t.Fatal("daemon shutdown waited past the bounded native observation")
	}
	select {
	case <-returned:
	default:
		t.Fatal("completion worker outlived daemon Done")
	}
	s.bridges.mu.Lock()
	defer s.bridges.mu.Unlock()
	for _, entry := range s.bridges.entries {
		if entry.inFlight {
			t.Fatal("daemon Done left an active completion reservation")
		}
	}
	t.Logf("daemon cancelled and joined observation after %s", time.Since(started))
}

func TestReconnectCompletionHasItsOwnRetryDeadline(t *testing.T) {
	srv, _, s := newServerWithEngine(t)
	type observation struct {
		entered, deadline time.Time
		err               error
	}
	returned := make(chan observation, 1)
	s.bridges.batchProbe = func(ctx context.Context, _ []harnessenv.BridgeIncarnation) ([]harnessenv.BridgeObservation, error) {
		entered := time.Now()
		deadline, _ := ctx.Deadline()
		<-ctx.Done()
		returned <- observation{entered, deadline, ctx.Err()}
		return nil, ctx.Err()
	}
	started := time.Now()
	result(t, rpc(t, srv, "2026-07-28", "server/discover", reconnectParams(s, 8700)), "bounded request")
	var got observation
	select {
	case got = <-returned:
	case <-time.After(30 * time.Second): // a stuck worker, not a measurement
		t.Fatal("completion never reached its deadline")
	}
	if !errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatalf("worker ended without its own deadline: %v", got.err)
	}
	// The worker owns two seconds from admission, which lies between these two
	// times. Reading the deadline it was given, not how long the machine took
	// to act on it, holds on a loaded machine too.
	if got.deadline.Before(started.Add(2 * time.Second)) {
		t.Fatalf("worker had only %s from the request, not its own two seconds", got.deadline.Sub(started))
	}
	if got.deadline.After(got.entered.Add(2 * time.Second)) {
		t.Fatalf("worker bought a new retry budget: %s from entry", got.deadline.Sub(got.entered))
	}
}

func TestObsoleteBridgeReservationCannotFinishANewerGeneration(t *testing.T) {
	var b observedBridges
	old, _ := b.begin(8800, "generation")
	const key = "8800@generation"
	first := old[key].order
	// A derived view can be discarded/rebuilt independently of an admitted
	// completion. Exercise that invalidation rather than trusting a pointer.
	b.mu.Lock()
	delete(b.entries, key)
	b.mu.Unlock()
	next, _ := b.begin(8800, "generation")
	second := next[key].order
	if second <= first {
		t.Fatal("setup: generation did not advance")
	}
	b.finish(key, first, true)
	if !b.current(key, second) || b.current(key, first) {
		t.Fatal("old completion replaced the new in-flight reservation")
	}
	b.finish(key, second, true)
	b.finish(key, first, false)
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.entries) != 0 || !b.seen[key] {
		t.Fatal("old failure resurrected a completed newer observation")
	}
}
