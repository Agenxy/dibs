// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

type codexStartupBinding struct {
	agent, session, thread string
	created                uint64
}

// Recovery observes existing bindings once after replay. One worker reads
// bounded rollout tails off the writer, without opening the app or setting up
// mail receipts. It submits only typed terminal evidence.
func (e *Engine) startCodexTurnRecovery(ctx context.Context) {
	var bindings []codexStartupBinding
	for _, l := range e.state.Agents {
		if e.queueWakeEligible(l) && e.ownsHost(l) {
			bindings = append(bindings, codexStartupBinding{l.ID, wakeSessionOf(l), threadIDOf(l), l.CreatedSerial})
		}
	}
	if len(bindings) == 0 {
		return
	}
	finish := e.startWakeWorker("", "codex-startup-observation")
	go func() {
		defer finish()
		for _, binding := range bindings {
			turn := harnessenv.ReadRecentWakeTurn(ctx, binding.thread, time.Now())
			if ctx.Err() != nil {
				return
			}
			completed := turn.Completed[0]
			if completed.Outcome == "" || completed.StartedAt.IsZero() || completed.CompletedAt.Before(completed.StartedAt) {
				continue
			}
			report := &core.CodexTurnReport{
				Session: binding.session, Thread: binding.thread, CompletedAt: completed.CompletedAt,
				Outcome: completed.Outcome, Failures: consecutiveCodexFailures(turn.Completed[:]),
			}
			if completed.Outcome == core.CodexTurnModelRefusal {
				report.RefusalCause = string(completed.Cause)
			}
			if _, err := e.query(ctx, func() core.Result {
				e.recoverCodexTurn(binding, report, time.Now())
				return nil
			}); err != nil {
				return
			}
		}
	}()
}

func (e *Engine) recoverCodexTurn(binding codexStartupBinding, report *core.CodexTurnReport, now time.Time) {
	l := e.state.Agents[binding.agent]
	if !e.queueWakeEligible(l) || !e.ownsHost(l) || l.CreatedSerial != binding.created ||
		wakeSessionOf(l) != binding.session || threadIDOf(l) != binding.thread {
		return
	}
	prior := e.codexTurnReport(l)
	if prior != nil && !report.CompletedAt.After(prior.CompletedAt) {
		return
	}
	// Historical failures without a full streak do not open an episode.
	// A newer explicit success can close a previously ledgered episode.
	if report.Stuck() || (report.Outcome == core.CodexTurnSucceeded && prior != nil && prior.Failures != 0) {
		e.applyCodexTurnReport(l, prior, report, now)
	}
}
