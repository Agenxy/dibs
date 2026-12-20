// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"testing"
	"time"
)

func TestCodexTurnEvidenceFoldsOneContactPerBindingEpisode(t *testing.T) {
	const session = "01a10520-0000-7000-8000-000000000026"
	s := NewState("codex-turn", DefaultLimits())
	mustApply(t, s, &Op{
		Kind: OpRegister, Name: "worker", SessionID: session, Agent: &AgentInfo{HostID: "desktop"},
	}, t0)
	mustApply(t, s, &Op{Kind: OpRegister, Name: "lead"}, t0)
	mustApply(t, s, &Op{Kind: OpGrantRole, To: "lead", Mode: RoleCoordinator}, t0)
	if !s.Agents["worker"].SessionIsCurrent(session) {
		t.Fatal("setup: worker did not get its session binding")
	}

	report := CodexTurnReport{
		Session: session, Thread: session, CompletedAt: t0, Outcome: CodexTurnModelRefusal, Failures: 1,
	}
	op := Op{Kind: OpCodexTurnObserved, AgentID: "worker", To: "lead", CodexTurnReport: &report}

	for _, tc := range []struct {
		name string
		edit func(*Op, *CodexTurnReport)
	}{
		{"invalid binding", func(_ *Op, r *CodexTurnReport) { r.Session = "stale" }},
		{"different host", func(_ *Op, r *CodexTurnReport) { r.HostID = "other-desktop" }},
		{"unknown code", func(_ *Op, r *CodexTurnReport) { r.Outcome = "unknown" }},
		{"invalid failure count", func(_ *Op, r *CodexTurnReport) { r.Failures = 0 }},
		{"success cannot have a failure count", func(_ *Op, r *CodexTurnReport) { r.Outcome = CodexTurnSucceeded }},
		{"invalid coordinator", func(o *Op, _ *CodexTurnReport) { o.To = "worker" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad, evidence := op, report
			bad.CodexTurnReport = &evidence
			tc.edit(&bad, &evidence)
			if err := s.Admit(&bad); err == nil {
				t.Fatal("bad terminal evidence was admitted")
			}
		})
	}

	for _, tc := range []struct {
		outcome CodexTerminalOutcome
		count   int
		stuck   bool
		contact bool
	}{
		{CodexTurnModelRefusal, 1, false, false},
		{CodexTurnError, 2, false, false},
		{CodexTurnError, 3, true, true},
		{CodexTurnModelRefusal, 1, true, false},
		{CodexTurnSucceeded, 0, false, false},
		{CodexTurnModelRefusal, 3, true, true},
	} {
		report.Outcome, report.Failures = tc.outcome, tc.count
		report.CompletedAt = report.CompletedAt.Add(time.Second)
		before := s.Serial
		if err := s.Admit(&op); err != nil {
			t.Fatal(err)
		}
		_, evs, err := s.Apply(&op, report.CompletedAt)
		contact := len(evs) == 2 && evs[1].Type == "wake.turn_stuck" && evs[1].To == "lead"
		if err != nil || s.Serial != before+1 || s.Agents["worker"].CodexTurnReport.Stuck() != tc.stuck || contact != tc.contact {
			t.Fatalf("bad fold for %+v: state=%+v events=%+v err=%v", tc, s.Agents["worker"].CodexTurnReport, evs, err)
		}
		got, evs, err := s.Apply(&op, report.CompletedAt.Add(time.Minute))
		if err != nil || got["deduplicated"] != true || len(evs) != 0 || s.Serial != before+1 {
			t.Fatalf("replaying the same observation changed state: %v %v %v", got, evs, err)
		}
	}
}

func TestCodexRefusalAlertsDeduplicateLateAttribution(t *testing.T) {
	const session = "01a10520-0000-7000-8000-000000000026"
	s := NewState("codex-refusal", DefaultLimits())
	mustApply(t, s, &Op{Kind: OpRegister, Name: "worker", SessionID: session}, t0)
	mustApply(t, s, &Op{Kind: OpRegister, Name: "lead"}, t0)
	mustApply(t, s, &Op{Kind: OpRegister, Name: "sender"}, t0)
	mustApply(t, s, &Op{Kind: OpGrantRole, To: "lead", Mode: RoleCoordinator}, t0)
	report := CodexTurnReport{
		Session: session, Thread: session, CompletedAt: t0, Outcome: CodexTurnModelRefusal,
		Failures: 1, RefusalCause: "cyber_policy", RefusalNotified: []string{"lead", "lead"},
	}
	op := Op{Kind: OpCodexTurnObserved, AgentID: "worker", CodexTurnReport: &report}
	observe := func(want string) {
		t.Helper()
		if err := s.Admit(&op); err != nil {
			t.Fatal(err)
		}
		_, events, err := s.Apply(&op, report.CompletedAt)
		if err != nil {
			t.Fatal(err)
		}
		var recipients []string
		for _, event := range events {
			if event.Type == "wake.turn_refused" || event.Type == "wake.turn_stuck" {
				recipients = append(recipients, event.To)
			}
		}
		if want == "" && len(recipients) != 0 || want != "" && (len(recipients) != 1 || recipients[0] != want) {
			t.Fatalf("refusal recipients %v, want %q", recipients, want)
		}
	}
	observe("lead")
	report.RefusalNotified = []string{"sender"}
	observe("sender")
	before := s.Serial
	observe("")
	if s.Serial != before {
		t.Fatal("replayed attribution advanced the ledger")
	}
	report.CompletedAt = t0.Add(time.Second)
	report.Failures = 3
	op.To = "lead"
	observe("")
	report.CompletedAt = t0.Add(2 * time.Second)
	report.Outcome, report.Failures, report.RefusalCause, report.RefusalNotified = CodexTurnSucceeded, 0, "", nil
	observe("")
	// Delayed attribution from the previous streak cannot reopen it.
	report.CompletedAt = t0.Add(time.Second)
	report.Outcome, report.Failures, report.RefusalCause = CodexTurnModelRefusal, 1, "cyber_policy"
	report.RefusalNotified = []string{"sender"}
	observe("")
	report.CompletedAt = t0.Add(3 * time.Second)
	observe("sender")
}
