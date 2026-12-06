// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"log/slog"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

func (e *Engine) codexTurnReport(l *core.Agent) *core.CodexTurnReport {
	if !e.queueWakeEligible(l) {
		return nil
	}
	r := l.CodexTurnReport
	if r == nil || r.Session != wakeSessionOf(l) || r.Thread != threadIDOf(l) {
		return nil
	}
	return r
}

// Terminal records come in newest first. Settle them in order even if one
// filesystem event covered several. The watcher already validated the binding.
func (e *Engine) recordCodexTurn(l *core.Agent, watch *senderWakeWatch, now time.Time) {
	var offer time.Time
	for _, receipt := range watch.items {
		if offer.IsZero() || receipt.offered.Before(offer) {
			offer = receipt.offered
		}
	}
	completed := watch.turn.Completed[:]
	for i := len(completed) - 1; i >= 0; i-- {
		turn := completed[i]
		prior := e.codexTurnReport(l)
		if !newCodexCompletion(turn, prior, offer) {
			continue
		}
		report := &core.CodexTurnReport{
			Session: watch.fence.session, Thread: watch.fence.thread, CompletedAt: turn.CompletedAt,
			Outcome: turn.Outcome, Failures: consecutiveCodexFailures(completed[i:]),
		}
		if !e.applyCodexTurnReport(l, prior, report, now) {
			return
		}
	}
}

func (e *Engine) applyCodexTurnReport(l *core.Agent, prior, report *core.CodexTurnReport, now time.Time) bool {
	op := &core.Op{Kind: core.OpCodexTurnObserved, AgentID: l.ID, CodexTurnReport: report}
	if report.Stuck() && !prior.Stuck() {
		op.To = e.stalledWorkCoordinator(l.ID, "")
	}
	if err := e.state.Admit(op); err != nil {
		slog.Error("could not admit Codex terminal observation", "agent", l.ID, "err", err)
		return false
	}
	if _, err := e.applyAndLedger(op, now); err != nil {
		slog.Error("could not record Codex terminal observation", "agent", l.ID, "err", err)
		return false
	}
	return true
}

func newCodexCompletion(turn harnessenv.WakeTurnCompletion, prior *core.CodexTurnReport, offer time.Time) bool {
	if turn.Outcome == "" || turn.StartedAt.IsZero() || turn.CompletedAt.Before(turn.StartedAt) {
		return false
	}
	if prior == nil {
		return turn.Failed() && !offer.IsZero() && !turn.StartedAt.Before(offer)
	}
	return turn.CompletedAt.After(prior.CompletedAt) && (turn.Failed() || prior.Failures != 0)
}

func consecutiveCodexFailures(completed []harnessenv.WakeTurnCompletion) int {
	count := 0
	for _, turn := range completed {
		if !turn.Failed() || turn.StartedAt.IsZero() || turn.CompletedAt.Before(turn.StartedAt) {
			break
		}
		count++
	}
	return count
}

func (e *Engine) decorateCodexTurnFailure(view core.Result, l *core.Agent) {
	r := e.codexTurnReport(l)
	if r == nil || r.Failures == 0 {
		return
	}
	view["outcome"] = "turn_failed:" + string(r.Outcome)
	view["turn_failed_at"] = r.CompletedAt
	view["consecutive_failures"] = r.Failures
	view["stuck"] = r.Stuck()
}

func (e *Engine) decorateFailedWakeRead(out core.Result, reader *core.Agent, message *core.Message, now time.Time) {
	if message.From != reader.ID {
		return
	}
	if view := e.senderWakeView(e.state.Agents[message.To], message, now); view["turn_failed_at"] != nil {
		out["queue_wake"] = view
	}
}

func (e *Engine) failedSenderWake(agent string, fence nativeContactFence, id uint64) bool {
	w := e.senderWakeWatches[agent]
	if w == nil || w.fence != fence {
		return false
	}
	receipt := w.items[id]
	return receipt != nil && receipt.failure.Failed()
}
