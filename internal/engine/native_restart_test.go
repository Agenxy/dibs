// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

// Enter at the same ledgered restart observation and dispatcher as the watcher.
// Only the process observation and external app are fixtures.
func TestNativeAppRestartUsesOwnedThreadWithoutQueueOrOpen(t *testing.T) {
	s := testcodexipc.Start(t, "idle", nil)
	e, ctx, _, _ := nativeAppEngine(t)
	e.SetAppRestartDefaults(time.Hour, time.Hour, true, true)
	previous := appRestartEpoch.Load()
	appRestartEpoch.Store(func() (string, bool) { return "app:new", true })
	t.Cleanup(func() { appRestartEpoch.Store(previous) })
	now := time.Now()
	var plans []wakePlan
	var interval time.Duration
	res, err := e.query(ctx, func() core.Result {
		e.wakers.mu.Lock()
		e.wakers.queued = map[string]time.Time{"worker": now}
		e.wakers.mu.Unlock()
		if _, _, baselineErr := e.observeAppRestart("", "app:old", now, nil); baselineErr != nil {
			return core.Result{"error": baselineErr}
		}
		before := e.snapshotAppRestart(now)
		var observeErr error
		plans, interval, observeErr = e.observeAppRestart("app:old", "app:new", now, before)
		return core.Result{"error": observeErr, "plans": len(plans)}
	})
	if err != nil || res["error"] != nil || res["plans"] != 1 {
		t.Fatalf("setup restart did not apply: %v %v", res, err)
	}
	// The fixture records input before writing its reply. Finish delivery before
	// cleanup can cancel the IPC client while it is waiting for that reply.
	deliveryCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	e.deliverAppRestart(deliveryCtx, "app:new", plans, interval)
	if err := deliveryCtx.Err(); err != nil {
		t.Fatalf("restart delivery did not finish: %v", err)
	}
	if outcome := plans[0].nativeOutcome; outcome == nil || !outcome.OK || outcome.Disposition != "accepted" {
		t.Fatalf("restart input did not receive a native acceptance reply: %+v", outcome)
	}
	calls := s.Inputs()
	if len(calls) != 1 {
		t.Fatalf("restart sent %d native inputs, want 1", len(calls))
	}
	p := calls[0]["params"].(map[string]any)["turnStart"].(map[string]any)["request"].(map[string]any)
	if text := p["input"].([]any)[0].(map[string]any)["text"]; text != "Dibs: the ChatGPT app restarted. Your pre-restart declarations are on the board." {
		t.Fatalf("unexpected restart notice: %v", text)
	}
}
