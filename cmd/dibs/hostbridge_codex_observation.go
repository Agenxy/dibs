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
