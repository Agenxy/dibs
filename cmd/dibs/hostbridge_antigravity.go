// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"log/slog"
	"path/filepath"
	"time"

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
	if err := submit(ctx, wr.Pending.AppendTo(wakeexec.Compose(wr.MsgType))); err != nil {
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

// The control lane is bounded and tied to the connection. A slow
// conversation lookup leaves the four ordinary delivery workers available.
func (b *wakeBridge) readOnlyHostChecks(parent context.Context) (chan<- engine.WakeRequest, func()) {
	ctx, cancel := context.WithCancel(parent)
	probes := make(chan engine.WakeRequest, 4)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case wr := <-probes:
				if ctx.Err() == nil {
					switch {
					case wr.CodexCheck != nil:
						b.observeCodex(ctx, wr)
					case wr.ClaudeObservation != "":
						b.attestClaude(ctx, wr)
					default:
						b.attestAntigravity(ctx, wr)
					}
				}
			}
		}
	}()
	return probes, func() {
		cancel()
		<-done
	}
}

func (b *wakeBridge) dispatchStreamFrame(ctx context.Context, wr engine.WakeRequest, probes chan<- engine.WakeRequest) {
	if !wr.ReadOnly() {
		b.dispatch(ctx, wr)
		return
	}
	if wr.ClaudeObservation != "" {
		slog.Debug("joined Claude observation received", "host", b.host, "request", wr.ID)
	}
	select {
	case probes <- wr:
	default:
		slog.Warn("joined host control lane over capacity; the challenge will expire", "request", wr.ID)
	}
}

func (b *wakeBridge) attestAntigravity(ctx context.Context, wr engine.WakeRequest) {
	result := engine.WakeResult{ID: wr.ID, Host: b.host, Attestation: wr.Attestation}
	if b.acceptsAntigravity(wr) {
		probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		result.OK = b.verifyAntigravity(probeCtx, wr.Thread, wr.CWD) == nil
		cancel()
	}
	reportCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := b.report(reportCtx, result); err != nil {
		slog.Debug("the hub refused the Antigravity attestation", "request", wr.ID, "err", err)
	}
}
