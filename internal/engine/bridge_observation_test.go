// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

func TestBridgeCompletionChecksGenerationOnWriter(t *testing.T) {
	for _, kind := range []string{"catalog", "reconnect"} {
		t.Run(kind, func(t *testing.T) {
			e, ctx, cancel := runningEngine(t)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			open := func() { once.Do(func() { close(release) }) }
			t.Cleanup(func() { open(); cancel(); <-e.Done() })
			const pid, stamp = 8500, "generation-fixture"
			key := "8500@generation-fixture"
			if err := e.ObserveBridgeToolCatalog(ctx, "", BridgeToolCatalog{PID: pid, StartedAt: stamp}); err != nil {
				t.Fatal(err)
			}
			go func() { _, _ = e.query(ctx, func() core.Result { close(entered); <-release; return nil }) }()
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("setup: writer was not held")
			}
			var current atomic.Bool
			current.Store(true)
			trace := &RequestStageTrace{}
			trace.Reset()
			queued := WithRequestStageTrace(ctx, trace)
			done := make(chan error, 1)
			app := harnessenv.AppIncarnation{PID: 8600, Start: stamp}
			go func() {
				if kind == "catalog" {
					done <- e.VerifyBridgeIncarnation(queued, pid, stamp, true, current.Load)
				} else {
					done <- e.AppReconnected(queued, e.HostID(), app, current.Load)
				}
			}()
			deadline := time.After(time.Second)
			tick := time.NewTicker(time.Millisecond)
			defer tick.Stop()
			for {
				stage, _ := trace.current()
				if stage == "writer_wait" {
					break
				}
				select {
				case <-deadline:
					t.Fatal("setup: completion was never queued at the writer")
				case <-tick.C:
				}
			}
			// A newer generation wins after the old result was submitted but
			// before its writer action. A pre-enqueue check alone is too early.
			current.Store(false)
			open()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			_, err := e.query(ctx, func() core.Result {
				if e.toolCatalogs[key].present {
					t.Error("obsolete catalog result overwrote newer evidence")
				}
				if _, exists := e.appReconnects[appReconnectKey(e.HostID(), app)]; exists {
					t.Error("obsolete reconnect result entered engine state")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			// Positive control through the same APIs: current evidence applies.
			current.Store(true)
			if err := e.VerifyBridgeIncarnation(ctx, pid, stamp, true, current.Load); err != nil {
				t.Fatal(err)
			}
			if err := e.AppReconnected(ctx, e.HostID(), app, current.Load); err != nil {
				t.Fatal(err)
			}
			_, err = e.query(context.Background(), func() core.Result {
				if !e.toolCatalogs[key].present {
					t.Error("current catalog evidence was not applied")
				}
				if _, exists := e.appReconnects[appReconnectKey(e.HostID(), app)]; !exists {
					t.Error("current reconnect was not applied")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBridgeObservationAdmissionSurvivesCallerCancellation(t *testing.T) {
	e, ctx, cancel := runningEngine(t)
	writerEntered, releaseWriter := make(chan struct{}), make(chan struct{})
	workerEntered, releaseWorker := make(chan struct{}), make(chan struct{})
	var writerOnce, workerOnce sync.Once
	openWriter := func() { writerOnce.Do(func() { close(releaseWriter) }) }
	openWorker := func() { workerOnce.Do(func() { close(releaseWorker) }) }
	t.Cleanup(func() { openWriter(); openWorker(); cancel(); <-e.Done() })
	go func() { _, _ = e.query(ctx, func() core.Result { close(writerEntered); <-releaseWriter; return nil }) }()
	select {
	case <-writerEntered:
	case <-time.After(time.Second):
		t.Fatal("setup: writer did not enter hold")
	}
	trace := &RequestStageTrace{}
	trace.Reset()
	caller, stop := context.WithCancel(WithRequestStageTrace(ctx, trace))
	defer stop()
	type admission struct {
		done <-chan struct{}
		err  error
	}
	returned := make(chan admission, 1)
	go func() {
		done, err := e.ObserveBridge(caller, func(context.Context) { close(workerEntered); <-releaseWorker })
		returned <- admission{done, err}
	}()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	deadline := time.After(time.Second)
	for {
		stage, _ := trace.current()
		if stage == "writer_wait" {
			break
		}
		select {
		case <-deadline:
			t.Fatal("setup: observer admission was never queued")
		case <-tick.C:
		}
	}
	stop()
	select {
	case result := <-returned:
		t.Fatalf("disconnect made admitted-worker ownership ambiguous: %v", result.err)
	case <-time.After(20 * time.Millisecond):
	}
	openWriter()
	var result admission
	select {
	case result = <-returned:
		if result.err != nil {
			t.Fatal("definitive admission failed:", result.err)
		}
	case <-time.After(time.Second):
		t.Fatal("released writer did not acknowledge observation")
	}
	select {
	case <-workerEntered:
	case <-time.After(time.Second):
		t.Fatal("acknowledged worker never ran")
	}
	openWorker()
	select {
	case <-result.done:
	case <-time.After(time.Second):
		t.Fatal("admitted observation was not joined")
	}
}
