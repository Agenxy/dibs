// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "time"

// OpCodexTurnObserved folds verified terminal metadata into the bound agent.
const OpCodexTurnObserved = "codex_turn_observed"

// CodexTurnFailureThreshold is the number of consecutive failures that opens an episode.
const CodexTurnFailureThreshold = 3

// CodexTerminalOutcome is the result reported by a verified task completion.
type CodexTerminalOutcome string

// Terminal outcomes derived from reply presence and the harness error code.
const (
	CodexTurnSucceeded    CodexTerminalOutcome = "succeeded"
	CodexTurnModelRefusal CodexTerminalOutcome = "model_refusal"
	CodexTurnError        CodexTerminalOutcome = "error"
)

// CodexTurnReport is terminal metadata for a verified local app binding.
// Retaining the last successful observation also fences delayed callbacks.
type CodexTurnReport struct {
	Session     string               `json:"session"`
	Thread      string               `json:"thread"`
	CompletedAt time.Time            `json:"completed_at"`
	Outcome     CodexTerminalOutcome `json:"outcome"`
	Failures    int                  `json:"failures"`
}

// Stuck reports whether the observation reached the failure threshold.
func (r *CodexTurnReport) Stuck() bool {
	return r != nil && r.Failures >= CodexTurnFailureThreshold
}

func (s *State) admitCodexTurnObserved(op *Op) error {
	worker, report := s.Agents[op.AgentID], op.CodexTurnReport
	if worker.Retired() || report == nil || report.Session == "" || !worker.SessionIsCurrent(report.Session) ||
		!LooksLikeThreadID(report.Thread) || report.CompletedAt.IsZero() || !report.validOutcome() {
		return errf("E_BAD_TURN_EVIDENCE", "observe a typed terminal event on the current Codex binding",
			"invalid Codex turn evidence")
	}
	if op.To != "" {
		coordinator := s.Agents[op.To]
		if coordinator.Retired() || !coordinator.IsCoordinator() || op.To == worker.ID {
			return errf("E_BAD_TURN_EVIDENCE", "select another registered coordinator", "invalid Codex incident recipient")
		}
	}
	return nil
}

func (r CodexTurnReport) validOutcome() bool {
	switch r.Outcome {
	case CodexTurnSucceeded:
		return r.Failures == 0
	case CodexTurnError, CodexTurnModelRefusal:
		return r.Failures > 0 && r.Failures <= CodexTurnFailureThreshold
	default:
		return false
	}
}

func (s *State) applyCodexTurnObserved(op *Op, now time.Time) (Result, []Event, error) {
	worker := s.Agents[op.AgentID]
	if worker == nil || op.CodexTurnReport == nil {
		return nil, nil, errf("E_BAD_TURN_EVIDENCE", "inspect the bound agent and terminal observation",
			"Codex observation is incomplete")
	}
	report := *op.CodexTurnReport
	prior := worker.CodexTurnReport
	same := prior != nil && prior.Session == report.Session && prior.Thread == report.Thread
	if same && !report.CompletedAt.After(prior.CompletedAt) {
		return Result{"ok": true, "deduplicated": true}, nil, nil
	}
	wasStuck := same && prior.Stuck()
	if wasStuck && report.Outcome != CodexTurnSucceeded {
		report.Failures = CodexTurnFailureThreshold
	}
	worker.CodexTurnReport = &report
	events := []Event{{Type: "wake.turn_observed", Agent: worker.ID}}
	if report.Stuck() && !wasStuck && op.To != "" {
		events = append(events, Event{
			Type: "wake.turn_stuck", Agent: worker.ID, To: op.To,
			Data: map[string]any{"from": "dibs", "msg_type": "notice", "failure": string(report.Outcome)},
		})
	}
	s.finish(&events, now)
	return Result{"ok": true}, events, nil
}
