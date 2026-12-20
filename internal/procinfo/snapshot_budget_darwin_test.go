// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package procinfo

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

func fixtureSnapshot(pid int32) []byte {
	raw := make([]byte, unix.SizeofKinfoProc)
	row := (*unix.KinfoProc)(unsafe.Pointer(&raw[0]))
	row.Proc.P_pid, row.Eproc.Ppid = pid, 1
	row.Proc.P_starttime.Sec = 1700000000
	copy(row.Proc.P_comm[:], "fixture\x00ignored")
	return raw
}

func useSnapshotReader(t *testing.T, read func() ([]byte, error)) *snapshotInventory {
	t.Helper()
	previous := darwinSnapshots
	r := &snapshotInventory{slot: make(chan struct{}, 1), read: read}
	darwinSnapshots = r
	t.Cleanup(func() {
		waitSnapshotSlot(t, r)
		darwinSnapshots = previous
	})
	return r
}

func waitSnapshotSlot(t *testing.T, r *snapshotInventory) {
	t.Helper()
	deadline := time.After(time.Second)
	for len(r.slot) != 0 {
		select {
		case <-deadline:
			t.Fatal("setup: fixture did not release and join its native read")
		case <-time.After(time.Millisecond):
		}
	}
}

func snapshotAsync(ctx context.Context) <-chan snapshotOutcome {
	done := make(chan snapshotOutcome, 1)
	go func() { rows, err := Snapshot(ctx); done <- snapshotOutcome{rows, err} }()
	return done
}

func TestSnapshotDeadlineDoesNotFanOutOrCache(t *testing.T) {
	var calls atomic.Int32
	entered, release := make(chan struct{}, 1), make(chan struct{})
	r := useSnapshotReader(t, func() ([]byte, error) {
		n := calls.Add(1)
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release // kernel ignores the caller's cancellation
		return fixtureSnapshot(100 + n), nil
	})
	var once sync.Once
	stop := func() { once.Do(func() { close(release) }) }
	t.Cleanup(stop)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	done := snapshotAsync(ctx)
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("setup: native read was never entered")
	}
	select {
	case result := <-done:
		if !errors.Is(result.err, context.DeadlineExceeded) || result.rows != nil {
			t.Fatalf("stalled call returned evidence: %+v", result)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("stalled native call owned the caller past its deadline")
	}
	for range 4 {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
		rows, err := Snapshot(ctx)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || rows != nil {
			t.Fatalf("waiter acquired stale evidence: %v %v", rows, err)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("timed-out callers spawned %d kernel calls instead of one", got)
	}
	stop()
	waitSnapshotSlot(t, r)
	for _, want := range []int{102, 103} {
		rows, err := Snapshot(t.Context())
		if err != nil || len(rows) != 1 || rows[0].PID != want || rows[0].Comm != "fixture" {
			t.Fatalf("a new call reused late/cached data, want PID %d: %v %v", want, rows, err)
		}
	}
}

func TestSnapshotBackgroundCallerHasOneSecondBudget(t *testing.T) {
	release := make(chan struct{})
	useSnapshotReader(t, func() ([]byte, error) { <-release; return fixtureSnapshot(42), nil })
	t.Cleanup(func() { close(release) })
	started := time.Now()
	select {
	case result := <-snapshotAsync(context.Background()):
		if !errors.Is(result.err, context.DeadlineExceeded) || result.rows != nil ||
			time.Since(started) > 1300*time.Millisecond {
			t.Fatalf("background caller was not bounded at one second: %+v after %s", result, time.Since(started))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("background caller waited for the uninterruptible kernel call")
	}
}

func TestSnapshotRetriesTableGrowthOnlyThreeTimes(t *testing.T) {
	for _, transient := range []bool{false, true} {
		t.Run(map[bool]string{false: "persistent", true: "transient"}[transient], func(t *testing.T) {
			calls := 0
			useSnapshotReader(t, func() ([]byte, error) {
				calls++
				if calls > 3 {
					return nil, unix.EIO // make a fourth attempt fail loudly, not hang the guard
				}
				if transient && calls == 3 {
					return fixtureSnapshot(42), nil
				}
				return nil, unix.ENOMEM
			})
			rows, err := Snapshot(t.Context())
			if calls != 3 || transient && (err != nil || len(rows) != 1) || !transient && !errors.Is(err, unix.ENOMEM) {
				t.Fatalf("table-growth policy drifted: calls=%d rows=%v err=%v", calls, rows, err)
			}
		})
	}
}

func TestSnapshotRejectsMalformedNativeRows(t *testing.T) {
	for _, length := range []int{1, unix.SizeofKinfoProc - 1, unix.SizeofKinfoProc + 1, 2*unix.SizeofKinfoProc - 1} {
		t.Run(fmt.Sprint(length), func(t *testing.T) {
			raw := make([]byte, length)
			copy(raw, fixtureSnapshot(42)) // a valid prefix must not escape as a partial list
			useSnapshotReader(t, func() ([]byte, error) { return raw, nil })
			if rows, err := Snapshot(t.Context()); err == nil || rows != nil {
				t.Fatalf("partial kernel structure became process evidence: %v %v", rows, err)
			}
		})
	}
}

func TestSnapshotCancelledCallerDoesNotStartNativeWork(t *testing.T) {
	useSnapshotReader(t, func() ([]byte, error) { t.Error("cancelled caller entered kernel"); return nil, nil })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if rows, err := Snapshot(ctx); !errors.Is(err, context.Canceled) || rows != nil {
		t.Fatalf("cancelled caller obtained evidence: %v %v", rows, err)
	}
}

func TestSnapshotRequestBudgetSurvivesDetachedRetry(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	useSnapshotReader(t, func() ([]byte, error) {
		calls.Add(1)
		<-release
		return fixtureSnapshot(42), nil
	})
	t.Cleanup(func() { close(release) })
	parent, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer cancel()
	scope := context.WithoutCancel(WithSnapshotBudget(parent))
	started := time.Now()
	for range 3 {
		// Re-wrapping a sibling or detaching daemon work must not reset it.
		rows, err := Snapshot(WithSnapshotBudget(scope))
		if rows != nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expired native budget returned evidence: %v %v", rows, err)
		}
	}
	if elapsed := time.Since(started); elapsed > 200*time.Millisecond || calls.Load() != 1 {
		t.Fatalf("sibling inventories bought fresh waits: elapsed=%s calls=%d", elapsed, calls.Load())
	}
	if scope.Err() != nil {
		t.Fatal("native evidence budget cancelled unrelated request work")
	}
}
