// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestSelfWakeCohortChangeDoesNotSpendTheFailedWritesRetry(t *testing.T) {
	var cohort, offers, writes atomic.Uint64
	var surrendered atomic.Bool
	written := make(chan string, 1)
	w := &selfWaker{cooldown: 5 * time.Millisecond}
	w.fenceFn = func() func() bool {
		captured := cohort.Load()
		return func() bool { return cohort.Load() == captured }
	}
	w.offerFn = func(string) (string, func(bool), error) {
		return "original-cause", nil, nil
	}
	w.retryOfferFn = func(string) (string, func(bool), error) {
		if offers.Add(1) == 1 {
			cohort.Add(1) // source release while the real refresh is in flight
			return "released-member", nil, nil
		}
		return "surviving-original-cause", nil, nil
	}
	w.deliverFn = func(notice string) error {
		if writes.Add(1) == 1 {
			return errors.New("fixture: ambiguous socket timeout")
		}
		written <- notice
		return nil
	}
	w.surrenderFn = func() { surrendered.Store(true) }
	t.Cleanup(func() {
		w.mu.Lock()
		w.version++
		if w.timer != nil {
			w.timer.Stop()
		}
		w.mu.Unlock()
		recordWakePending(false, "")
	})
	if err := w.wake("original-cause"); err == nil {
		t.Fatal("setup: the first write did not fail")
	}
	select {
	case notice := <-written:
		if notice != "surviving-original-cause" || writes.Load() != 2 || surrendered.Load() {
			t.Fatal("cohort rebuild wrote a released member or spent the bounded socket retry")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cohort rebuild lost the surviving failed-write retry")
	}
}
