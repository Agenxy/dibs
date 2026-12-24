// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

func TestNudgeActualEngineRestartPermitsOneMoreExplicitAttempt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DIBS_DIR", t.TempDir())
	ipc := testcodexipc.Start(t, "idle", nil)
	binary := filepath.Join(t.TempDir(), "codex")
	e, ctx, cancel, sender := shutdownWakeEngine(t, binary, 0)
	e.SetHumanNotifier(noContactDesktop{})
	f := usageCheckFixtureFrom(t, &acceptedContactFixture{e: e, ctx: ctx, ipc: ipc, sender: sender})
	id := transitionPendingMail(t, f)
	waitUsageReceipt(t, f, id, "held")
	first, err := e.Nudge(ctx, sender, "worker")
	if err != nil || first["nudge_id"] == nil {
		t.Fatalf("setup: initial nudge: %v %v", first, err)
	}
	waitNudgeResult(t, f)
	var state *core.State
	_, err = e.query(ctx, func() core.Result {
		state = core.NewState("wake-shutdown", core.DefaultLimits())
		for _, op := range e.led.(*memLedger).ops {
			if _, _, foldErr := state.Apply(op, time.Now()); foldErr != nil {
				return core.Result{"error": foldErr}
			}
		}
		return nil
	})
	if err != nil || state == nil || state.Messages[id] == nil {
		t.Fatalf("setup: restart fold failed: %v", err)
	}
	cancel()
	<-e.Done()
	e = New(state, &memLedger{}, deadProber{})
	e.SetHumanNotifier(noContactDesktop{})
	e.SetWakeCommands(map[string]WakeCommand{"codex": {Argv: []string{
		binary, "queue", "--thread", "{thread}", "--message", "{message}",
	}}})
	ctx, cancel = context.WithCancel(context.Background())
	go e.Run(ctx)
	t.Cleanup(func() { cancel(); <-e.Done() })
	f.e, f.ctx = e, ctx
	// Enter through a real bounded send check; no retained usage cause or
	// manual reservation from the first engine is copied into this engine.
	secondMail := transitionPendingMail(t, f)
	waitUsageReceipt(t, f, secondMail, "held")
	second, err := e.Nudge(ctx, sender, "worker")
	if err != nil || second["nudge_id"] == nil || second["nudge_id"] == first["nudge_id"] {
		t.Fatalf("restart did not permit one new explicit receipt: %v %v", second, err)
	}
	waitNudgeResult(t, f)
	repeat, err := e.Nudge(ctx, sender, "worker")
	if err != nil || repeat["nudge_id"] != second["nudge_id"] || len(ipc.Inputs()) != 3 {
		t.Fatalf("restart allowance was not bounded to one extra attempt: %v %v inputs=%d", repeat, err, len(ipc.Inputs()))
	}
}
