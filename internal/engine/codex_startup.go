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
	agent, session, thread, host string
	created, activation          uint64
}

func startupCodexBinding(l *core.Agent, host string) codexStartupBinding {
	return codexStartupBinding{l.ID, wakeSessionOf(l), threadIDOf(l), host, l.CreatedSerial, l.Activation}
}

// CodexStartupObservation is the bounded terminal evidence from the app's
// own rollout. The hub supplies the session identity and any alert routing.
type CodexStartupObservation struct {
	CompletedAt  time.Time                 `json:"completed_at"`
	Outcome      core.CodexTerminalOutcome `json:"outcome"`
	Failures     int                       `json:"failures"`
	RefusalCause string                    `json:"refusal_cause,omitempty"`
}

// ReadCodexStartupObservation reads a bounded rollout tail on the app host.
func ReadCodexStartupObservation(ctx context.Context, thread string) *CodexStartupObservation {
	turn := harnessenv.ReadRecentWakeTurn(ctx, thread, time.Now())
	completed := turn.Completed[0]
	if ctx.Err() != nil || completed.Outcome == "" ||
		completed.StartedAt.IsZero() || completed.CompletedAt.Before(completed.StartedAt) {
		return nil
	}
	observation := &CodexStartupObservation{
		CompletedAt: completed.CompletedAt, Outcome: completed.Outcome, Failures: consecutiveCodexFailures(turn.Completed[:]),
	}
	if completed.Outcome == core.CodexTurnModelRefusal {
		observation.RefusalCause = string(completed.Cause)
	}
	return observation
}

// Recovery observes existing bindings once after replay. One worker reads
// bounded rollout tails off the writer, without opening the app or setting up
// mail receipts. It submits only typed terminal evidence.
func (e *Engine) startCodexTurnRecovery(ctx context.Context) {
	var bindings []codexStartupBinding
	for _, l := range e.state.Agents {
		if e.queueWakeEligible(l) && e.ownsHost(l) {
			bindings = append(bindings, startupCodexBinding(l, ""))
		}
	}
	if len(bindings) == 0 {
		return
	}
	finish := e.startWakeWorker("", "codex-startup-observation")
	go func() {
		defer finish()
		for _, binding := range bindings {
			observation := ReadCodexStartupObservation(ctx, binding.thread)
			if ctx.Err() != nil {
				return
			}
			if observation == nil {
				continue
			}
			if _, err := e.query(ctx, func() core.Result {
				e.recoverCodexTurn(binding, observation, time.Now())
				return nil
			}); err != nil {
				return
			}
		}
	}()
}

func (e *Engine) codexStartupBindingCurrent(binding codexStartupBinding, l *core.Agent) bool {
	if binding.host == "" && !e.ownsHost(l) {
		return false
	}
	return codexStartupCandidate(l) && startupCodexBinding(l, e.remoteHostOf(l)) == binding
}

func codexStartupCandidate(l *core.Agent) bool {
	return !l.Retired() && !invitedAgent(l) && surfaceOf(l) == harnessenv.ChatGPTApp && threadIDOf(l) != ""
}

func (e *Engine) recoverCodexTurn(binding codexStartupBinding, observation *CodexStartupObservation, now time.Time) {
	l := e.state.Agents[binding.agent]
	if !e.codexStartupBindingCurrent(binding, l) {
		return
	}
	report := &core.CodexTurnReport{
		Session: binding.session, Thread: binding.thread, HostID: binding.host, CompletedAt: observation.CompletedAt,
		Outcome: observation.Outcome, Failures: observation.Failures, RefusalCause: observation.RefusalCause,
	}
	prior := e.boundCodexTurnReport(l)
	if prior != nil && !report.CompletedAt.After(prior.CompletedAt) {
		return
	}
	// Historical failures without a full streak do not open an episode.
	// A newer explicit success can close a previously ledgered episode.
	if report.Stuck() || (report.Outcome == core.CodexTurnSucceeded && prior != nil && prior.Failures != 0) {
		e.applyCodexTurnReport(l, prior, report, now)
	}
}
