// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"runtime"
	"time"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/wakeexec"
)

func joinedCodexEpochObserver(joined bool, route boardconfig.WakeExec) func() (string, bool) {
	if joined && runtime.GOOS == "darwin" && len(route.Argv) != 0 {
		return harnessenv.ChatGPTAppEpoch
	}
	return nil
}

func (b *wakeBridge) observeCodex(ctx context.Context, wr engine.WakeRequest) {
	check := wr.CodexCheck
	if check == nil || check.Nonce == "" || wr.Host != b.host || !wr.NoNavigation ||
		(!check.AppEpoch && !core.LooksLikeThreadID(wr.Thread)) {
		return
	}
	observed := engine.CodexHostObservation{Nonce: check.Nonce}
	switch {
	case check.AppEpoch:
		if b.observeCodexEpoch == nil {
			return
		}
		if epoch, known := b.observeCodexEpoch(); known {
			observed.AppEpoch = epoch
		}
	case check.Contact:
		observed.Contact = b.observeCodexContact(ctx, wr.Thread, check.QueueIssuedAt)
	case check.Startup:
		readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		observed.Startup = engine.ReadCodexStartupObservation(readCtx, wr.Thread)
		cancel()
		if observed.Startup == nil {
			observed.Startup = &engine.CodexStartupObservation{}
		}
	default:
		observed.Turns = harnessenv.ObserveCodexTurns(wr.Thread, check.Turns)
	}
	reportCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = b.report(reportCtx, engine.WakeResult{
		ID: wr.ID, Host: b.host,
		CodexObservation: &observed,
	})
}

// Only a bounded metadata read on the app's own computer can extend its
// active-turn interval. There is no input or navigation on this route.
func (b *wakeBridge) observeCodexContact(
	ctx context.Context, thread string, issued time.Time,
) *engine.CodexContactObservation {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	const recent = 2 * time.Minute
	now := time.Now()
	turn := harnessenv.ReadWakeTurnContext(ctx, thread, now)
	var queue wakeexec.QueueContactEvidence
	if route := b.routes["codex"]; !issued.IsZero() && len(route.Argv) != 0 {
		queue = wakeexec.ObserveQueueContact(ctx, route.Argv[0], thread, issued, now.Add(-recent))
	}
	var app harnessenv.WakeAppLifetime
	if !turn.OpenToolCallAt.IsZero() {
		app = b.codexAppLifetime()
	}
	now = time.Now()
	observation := &engine.CodexContactObservation{ObservedAt: now, Queue: queue}
	if turn.ActiveSince(now, now.Add(-recent), app) {
		observation.TurnID, observation.StartedAt = turn.ID, turn.StartedAt
	}
	return observation
}
