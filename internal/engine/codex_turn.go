// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"log/slog"
	"slices"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

func (e *Engine) codexTurnReport(l *core.Agent) *core.CodexTurnReport {
	if !e.queueWakeEligible(l) {
		return nil
	}
	return e.boundCodexTurnReport(l)
}

// Read durable evidence for the current seat without reading the app or
// treating a joined startup observation as an input acceptance receipt.
func (e *Engine) boundCodexTurnReport(l *core.Agent) *core.CodexTurnReport {
	if !codexStartupCandidate(l) {
		return nil
	}
	r := l.CodexTurnReport
	if r == nil || r.Session != wakeSessionOf(l) || r.Thread != threadIDOf(l) {
		return nil
	}
	if r.HostID == "" && !e.ownsHost(l) || r.HostID != "" && l.Agent.HostID != r.HostID {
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
		e.noteCodexTurnCause(l.ID, turn)
		report := &core.CodexTurnReport{
			Session: watch.fence.session, Thread: watch.fence.thread, CompletedAt: turn.CompletedAt,
			Outcome: turn.Outcome, Failures: consecutiveCodexFailures(completed[i:]),
		}
		if turn.Outcome == core.CodexTurnModelRefusal {
			report.RefusalCause = string(turn.Cause)
			report.RefusalNotified = e.codexRefusalTargets(l, watch, turn)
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

// The watcher holds the actual messages covered by an accepted wake. A
// receipt must also identify the failed turn before attributing it to a sender.
func (e *Engine) codexRefusalTargets(
	l *core.Agent, watch *senderWakeWatch, turn harnessenv.WakeTurnCompletion,
) []string {
	var targets []string
	for id, receipt := range watch.items {
		if receipt.turnID == turn.ID && !turn.StartedAt.Before(receipt.offered) {
			if sender := e.codexRefusalSender(l, e.state.Messages[id], turn); sender != "" {
				targets = append(targets, sender)
			}
		}
	}
	if parent := e.state.OpenVouchedParent(l); parent != nil && parent.ID != l.ID {
		targets = append(targets, parent.ID)
	} else if lead := e.state.ProjectLead(l); lead != "" {
		targets = append(targets, lead)
	}
	slices.Sort(targets)
	return slices.Compact(targets)
}

func (e *Engine) codexRefusalSender(l *core.Agent, m *core.Message, turn harnessenv.WakeTurnCompletion) string {
	if m == nil || m.From == l.ID || turn.StartedAt.Before(m.SentAt) || !e.mailBelongsTo(m, l) ||
		e.state.Agents[m.From].Retired() || e.isTheHuman(m.From) {
		return ""
	}
	return m.From
}

// The queue adapter can confirm mail attribution after the terminal report
// was recorded. Enrich that exact report once, without opening a new episode.
func (e *Engine) recordLateCodexRefusalSender(
	l *core.Agent, m *core.Message, failure harnessenv.WakeTurnCompletion, now time.Time,
) {
	prior := e.codexTurnReport(l)
	if prior == nil || prior.Outcome != core.CodexTurnModelRefusal || prior.RefusalCause == "" ||
		!prior.CompletedAt.Equal(failure.CompletedAt) {
		return
	}
	sender := e.codexRefusalSender(l, m, failure)
	if sender == "" || slices.Contains(prior.RefusalNotified, sender) {
		return
	}
	report := *prior
	report.RefusalNotified = []string{sender}
	e.applyCodexTurnReport(l, prior, &report, now)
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
	if r.Outcome == core.CodexTurnModelRefusal {
		view["hint"] = core.CodexRefusalHint
		if r.RefusalCause != "" {
			view["cause"] = r.RefusalCause
		}
	}
	if c, ok := e.codexTurnCauses[l.ID]; ok && !r.CompletedAt.Before(c.completedAt) {
		view["cause"] = string(c.cause)
		if !c.retryAt.IsZero() {
			view["retry_at"] = c.retryAt.UTC()
		}
	}
}

func (e *Engine) decorateFailedWakeRead(out core.Result, reader *core.Agent, message *core.Message, now time.Time) {
	if message.From != reader.ID {
		return
	}
	seat := e.state.Agents[message.To]
	if n := e.currentUsageNudge(seat); n != nil && (reader.IsCoordinator() || nudgeKnownCaller(n, reader)) {
		out["nudge"] = e.nudgeView(seat)
	}
	view := e.senderWakeView(seat, message, now)
	if view["turn_failed_at"] == nil && view["usage_wake"] == nil {
		view = e.pendingFailureContext(seat, message)
	}
	if view["turn_failed_at"] != nil || view["usage_wake"] != nil {
		out["queue_wake"] = view
	}
}

// A held, unoffered message has no input receipt to fail. Report the seat's
// current failure as agent-wide context, never as that message's acceptance
// or a claim that its own turn failed.
func (e *Engine) pendingFailureContext(seat *core.Agent, message *core.Message) core.Result {
	r := e.codexTurnReport(seat)
	if r == nil || r.Failures == 0 || !e.queueWakeEligible(seat) ||
		!e.state.UnreadMailboxMail(message, seat.ID) {
		return nil
	}
	view := core.Result{"scope": "agent"}
	e.decorateCodexTurnFailure(view, seat)
	return view
}

func (e *Engine) failedSenderWake(agent string, fence nativeContactFence, id uint64) bool {
	w := e.senderWakeWatches[agent]
	if w == nil || w.fence != fence {
		return false
	}
	receipt := w.items[id]
	return receipt != nil && receipt.failure.Failed()
}

// codexTurnCause is what the rollout said about the newest failed turn when
// the failure belongs to the account rather than the thread. It is a derived
// view: a restarted daemon reconstructs it from a fresh bound rollout read
// before holding delivery. Missing evidence never becomes a hold.
type codexTurnCause struct {
	cause       harnessenv.CodexTurnCause
	retryAt     time.Time
	completedAt time.Time
}

func (e *Engine) noteCodexTurnCause(agent string, turn harnessenv.WakeTurnCompletion) {
	if !turn.Failed() || turn.Cause == "" {
		delete(e.codexTurnCauses, agent)
		if turn.Outcome == core.CodexTurnSucceeded {
			e.releaseUsageHold(agent, time.Now())
		}
		return
	}
	if e.codexTurnCauses == nil {
		e.codexTurnCauses = map[string]codexTurnCause{}
	}
	e.codexTurnCauses[agent] = codexTurnCause{cause: turn.Cause, retryAt: turn.RetryAt, completedAt: turn.CompletedAt}
}

// codexTurnCauseHint names an account-level cause in the stuck notice, so a
// coordinator does not go looking for stale hooks or a broken thread.
func (e *Engine) codexTurnCauseHint(agent string) string {
	c, ok := e.codexTurnCauses[agent]
	if r := e.state.Agents[agent]; r != nil && r.CodexTurnReport != nil &&
		r.CodexTurnReport.Outcome == core.CodexTurnModelRefusal {
		cause := r.CodexTurnReport.RefusalCause
		if cause == "" && ok {
			cause = string(c.cause)
		}
		if cause != "" {
			return " ChatGPT reported a model refusal (" + cause + "). " + core.CodexRefusalHint
		}
		return " " + core.CodexRefusalHint
	}
	if !ok || c.cause != harnessenv.CodexCauseUsageLimit {
		return ""
	}
	hint := " Cause: the ChatGPT account reports its usage limit is reached, so every turn ends at once; " +
		"the thread and its hooks are not at fault."
	if !c.retryAt.IsZero() {
		hint += " ChatGPT says to try again at " + wakeTime(c.retryAt) + "."
	}
	return hint
}
