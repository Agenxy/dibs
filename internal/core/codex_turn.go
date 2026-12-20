// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"slices"
	"time"
)

// OpCodexTurnObserved folds verified terminal metadata into the bound agent.
const OpCodexTurnObserved = "codex_turn_observed"

// CodexTurnFailureThreshold is the number of consecutive failures that opens an episode.
const CodexTurnFailureThreshold = 3

// CodexRefusalHint is shared by notices and the board's wake diagnostics.
const CodexRefusalHint = "Review the refusal and the task scope with the operator before proceeding."

// CodexTerminalOutcome is the result reported by a verified task completion.
type CodexTerminalOutcome string

// Terminal outcomes derived from reply presence and the harness error code.
const (
	CodexTurnSucceeded    CodexTerminalOutcome = "succeeded"
	CodexTurnModelRefusal CodexTerminalOutcome = "model_refusal"
	CodexTurnError        CodexTerminalOutcome = "error"
)

// CodexTurnReport is terminal metadata for a verified app binding.
// Retaining the last successful observation also fences delayed callbacks.
type CodexTurnReport struct {
	Session      string               `json:"session"`
	Thread       string               `json:"thread"`
	HostID       string               `json:"host_id,omitempty"`
	CompletedAt  time.Time            `json:"completed_at"`
	Outcome      CodexTerminalOutcome `json:"outcome"`
	Failures     int                  `json:"failures"`
	RefusalCause string               `json:"refusal_cause,omitempty"`
	// A writer observation proposes recipients; the folded report retains the
	// recipients already alerted in the current failure streak.
	RefusalNotified []string `json:"refusal_notified,omitempty"`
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
	if !report.matchesHost(worker) {
		return errf("E_BAD_TURN_EVIDENCE", "observe the current binding on its enrolled host",
			"Codex observation host does not match the agent")
	}
	if err := s.admitCodexRefusal(worker.ID, report); err != nil {
		return err
	}
	if op.To != "" {
		coordinator := s.Agents[op.To]
		if coordinator.Retired() || !coordinator.IsCoordinator() || op.To == worker.ID {
			return errf("E_BAD_TURN_EVIDENCE", "select another registered coordinator", "invalid Codex incident recipient")
		}
	}
	return nil
}

func (r CodexTurnReport) matchesHost(worker *Agent) bool {
	return r.HostID == "" || (worker.Agent != nil && worker.Agent.HostID == r.HostID)
}

func (s *State) admitCodexRefusal(worker string, report *CodexTurnReport) error {
	if report.RefusalCause != "" && (report.Outcome != CodexTurnModelRefusal ||
		(report.RefusalCause != "cyber_policy" && report.RefusalCause != "misalignment_policy_violation")) {
		return errf("E_BAD_TURN_EVIDENCE", "provide the verified refusal cause", "invalid Codex refusal cause")
	}
	for _, id := range report.RefusalNotified {
		if report.RefusalCause == "" || id == worker || s.Agents[id].Retired() {
			return errf("E_BAD_TURN_EVIDENCE", "select a current refusal alert recipient", "invalid Codex refusal recipient")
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
	report, alerts, duplicate := foldCodexTurn(worker, *op.CodexTurnReport)
	if duplicate {
		return Result{"ok": true, "deduplicated": true}, nil, nil
	}
	wasStuck := worker.CodexTurnReport.sameBinding(report) && worker.CodexTurnReport.Stuck()
	worker.CodexTurnReport = &report
	events := append([]Event{{Type: "wake.turn_observed", Agent: worker.ID}}, alerts...)
	if report.Stuck() && !wasStuck && op.To != "" && !slices.Contains(report.RefusalNotified, op.To) {
		events = append(events, Event{
			Type: "wake.turn_stuck", Agent: worker.ID, To: op.To,
			Data: map[string]any{"from": "dibs", "msg_type": "notice", "failure": string(report.Outcome)},
		})
	}
	s.finish(&events, now)
	return Result{"ok": true}, events, nil
}

func (r *CodexTurnReport) sameBinding(report CodexTurnReport) bool {
	return r != nil && r.Session == report.Session && r.Thread == report.Thread && r.HostID == report.HostID
}

func foldCodexTurn(worker *Agent, report CodexTurnReport) (CodexTurnReport, []Event, bool) {
	prior := worker.CodexTurnReport
	same := prior.sameBinding(report)
	if same && report.CompletedAt.Before(prior.CompletedAt) {
		return report, nil, true
	}
	recipients := report.RefusalNotified
	late := same && report.CompletedAt.Equal(prior.CompletedAt)
	if late {
		if report.RefusalCause == "" || report.RefusalCause != prior.RefusalCause {
			return report, nil, true
		}
		report = *prior
	}
	report.RefusalNotified = nil
	if same && report.Failures != 0 {
		report.RefusalNotified = slices.Clone(prior.RefusalNotified)
		if prior.Stuck() {
			report.Failures = CodexTurnFailureThreshold
		}
	}
	alerts := refusalEvents(worker.ID, &report, recipients)
	return report, alerts, late && len(alerts) == 0
}

func refusalEvents(worker string, report *CodexTurnReport, recipients []string) []Event {
	var alerts []Event
	if report.RefusalCause == "" {
		return alerts
	}
	for _, to := range recipients {
		if slices.Contains(report.RefusalNotified, to) {
			continue
		}
		report.RefusalNotified = append(report.RefusalNotified, to)
		alerts = append(alerts, Event{
			Type: "wake.turn_refused", Agent: worker, To: to,
			Data: map[string]any{"from": "dibs", "msg_type": "notice", "cause": report.RefusalCause},
		})
	}
	return alerts
}
