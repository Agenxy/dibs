// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"log/slog"
	"path/filepath"

	"github.com/agenxy/dibs/internal/antigravity"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/wakeexec"
)

func hostAntigravityAvailable(dir string) bool {
	joined, err := joinedHostProfile(dir)
	return err == nil && joined && antigravity.Installed()
}

func (b *wakeBridge) executeAntigravity(ctx context.Context, wr engine.WakeRequest) wakeexec.NativeOutcome {
	out := wakeexec.NativeOutcome{NoRetry: true, Disposition: "not_sent"}
	if !b.acceptsAntigravity(wr) {
		out.Detail = "the joined bridge cannot deliver this Antigravity native wake"
		return out
	}
	if stopped := b.fenceAntigravityWake(ctx, wr); stopped != nil {
		return *stopped
	}
	submit, err := b.prepareAntigravity(ctx, wr.Thread, wr.CWD)
	if err != nil || submit == nil {
		out.Detail = "the joined bridge could not verify the live Antigravity hub and workspace"
		return out
	}
	if stopped := b.fenceAntigravityWake(ctx, wr); stopped != nil {
		return *stopped
	}
	if err := submit(ctx, wakeexec.Compose(wr.MsgType)); err != nil {
		out.Disposition, out.Detail = "unknown", "Antigravity app acceptance is unconfirmed"
		return out
	}
	out.OK, out.Disposition = true, "accepted"
	out.Detail = "Antigravity app accepted the notice"
	return out
}

func (b *wakeBridge) acceptsAntigravity(wr engine.WakeRequest) bool {
	return b.antigravity && wr.Host == b.host && wr.NoNavigation && filepath.IsAbs(wr.CWD) &&
		isAntigravityHarness(wr.Harness)
}

func (b *wakeBridge) fenceAntigravityWake(ctx context.Context, wr engine.WakeRequest) *wakeexec.NativeOutcome {
	owed, err := b.wakeOwed(ctx, wr)
	if err != nil {
		return &wakeexec.NativeOutcome{
			NoRetry: true, Disposition: "not_sent",
			Detail: "the hub did not confirm that the Antigravity wake is still owed",
		}
	}
	if !owed {
		return &wakeexec.NativeOutcome{
			NoRetry: true, Settled: true, Disposition: "settled",
			Detail: "the original wake is no longer owed",
		}
	}
	return nil
}

func (b *wakeBridge) attestAntigravity(ctx context.Context, wr engine.WakeRequest) {
	result := engine.WakeResult{ID: wr.ID, Host: b.host, Attestation: wr.Attestation}
	if b.acceptsAntigravity(wr) {
		result.OK = b.verifyAntigravity(ctx, wr.Thread, wr.CWD) == nil
	}
	b.finish(wr.ID, wr.Agent)
	if err := b.report(ctx, result); err != nil {
		slog.Debug("the hub refused the Antigravity attestation", "request", wr.ID, "err", err)
	}
}
