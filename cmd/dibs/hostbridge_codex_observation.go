// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/harnessenv"
)

func (b *wakeBridge) observeCodex(ctx context.Context, wr engine.WakeRequest) {
	check := wr.CodexCheck
	if check == nil || check.Nonce == "" || wr.Host != b.host || !wr.NoNavigation ||
		!core.LooksLikeThreadID(wr.Thread) {
		return
	}
	observed := harnessenv.ObserveCodexTurns(wr.Thread, check.Turns)
	reportCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = b.report(reportCtx, engine.WakeResult{
		ID: wr.ID, Host: b.host,
		CodexObservation: &engine.CodexHostObservation{Nonce: check.Nonce, Turns: observed},
	})
}
