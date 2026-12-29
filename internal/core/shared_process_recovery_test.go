// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

type sharedRecoveryCase struct {
	s        *State
	op       *Op
	evidence *MergeEvidence
}

// Two active seats, "source" opened before "survivor", run in one observed
// process. An independent coordinator has proposed moving source's mailbox and
// the survivor is approving after one full idle window.
func newSharedRecoveryCase(t *testing.T) *sharedRecoveryCase {
	t.Helper()
	s := recoveryState()
	a, b := s.Agents["source"], s.Agents["survivor"]
	a.Status = StatusActive
	b.Token = "survivor-token"
	a.SeatHold = &SeatHold{Method: "nonce", Serial: 4}
	b.SeatHold = &SeatHold{Method: "nonce", Serial: 5}
	for _, row := range []*Agent{a, b} {
		row.PID, row.ProcStart = 4242, 99
	}
	s.Agents["lead"] = &Agent{
		ID: "lead", Name: "lead", Kind: KindPersistent, Status: StatusActive, CreatedSerial: 3, Role: RoleCoordinator,
		Agent:     &AgentInfo{HostID: "h", Harness: "Codex", Surface: "cli"},
		SessionID: "lead-session", CurrentSession: "lead-session", Slots: map[string]Slot{},
	}
	request := &RecoveryRequest{
		From: "source", Into: "survivor", SourceCreated: 1, SurvivorCreated: 2, CoordinatorCreated: 3,
	}
	request.Fence = s.SharedRecoveryFence(request, "lead")
	s.Messages[10] = &Message{
		Serial: 10, From: "lead", To: "survivor", Type: MsgRequest, State: MsgStatePending, Recovery: request,
	}
	since := time.Unix(5000, 0)
	op := &Op{
		Kind: OpRespond, Token: "survivor-token", MsgSerial: 10, Disposition: "approve",
		RecoveryActor: &MergeActor{ID: "lead", Created: 3, Authority: "coordinator", Evidence: MergeEvidence{
			Known: true, Live: true, Source: "source", Created: 1, Host: "h", PID: 4242, ProcStart: 99,
		}},
		SharedRecoveryWindow: &SharedRecoveryWindow{
			SourceOpened: 4, SurvivorOpened: 5, Since: since, ObservedAt: since.Add(s.Limits.IdleTTL),
		},
	}
	c := &sharedRecoveryCase{s: s, op: op, evidence: &op.RecoveryActor.Evidence}
	// Every refusal below changes one thing. That only means something while
	// the unchanged case is accepted.
	if err := s.Admit(op); err != nil {
		t.Fatalf("setup: the complete recovery approval must be admitted: %v", err)
	}
	return c
}

func requireRecoveryRefusal(t *testing.T, err error, code, text string) {
	t.Helper()
	var fault *Error
	if !errors.As(err, &fault) || fault.Code != code || fault.Hint == "" || !strings.Contains(fault.Msg, text) {
		t.Fatalf("want %s with a corrective hint and %q, got %v", code, text, err)
	}
}

// Moving a mailbox away from a seat whose program still runs is the exception.
// Each missing piece of evidence must keep the mailbox where it is.
func TestSharedProcessRecoveryRefusesEachMissingProof(t *testing.T) {
	const (
		live      = "E_AGENT_LIVE"
		seats     = "two active persistent seats"
		family    = "declared parent or child relationship"
		order     = "opened after the source's last opening"
		process   = "could not be verified in the same live local process"
		window    = "complete observation window"
		consent   = "independent coordinator and survivor consent"
		forbidden = "E_NOT_PERMITTED"
	)
	source := func(change func(*Agent)) func(*sharedRecoveryCase) {
		return func(c *sharedRecoveryCase) { change(c.s.Agents["source"]) }
	}
	survivor := func(change func(*Agent)) func(*sharedRecoveryCase) {
		return func(c *sharedRecoveryCase) { change(c.s.Agents["survivor"]) }
	}
	lead := func(change func(*Agent)) func(*sharedRecoveryCase) {
		return func(c *sharedRecoveryCase) { change(c.s.Agents["lead"]) }
	}
	evidence := func(change func(*MergeEvidence)) func(*sharedRecoveryCase) {
		return func(c *sharedRecoveryCase) { change(c.evidence) }
	}
	for _, tc := range []struct {
		name, code, text string
		change           func(*sharedRecoveryCase)
	}{
		{"source not active", live, seats, source(func(a *Agent) { a.Status = StatusDormant })},
		{"survivor not active", live, seats, survivor(func(a *Agent) { a.Status = StatusDormant })},
		{"ephemeral source", live, seats, source(func(a *Agent) { a.Kind = KindEphemeral })},
		{"other harness", live, seats, survivor(func(a *Agent) { a.Agent.Harness = "Claude Code" })},
		{"other host", live, seats, survivor(func(a *Agent) { a.Agent.HostID = "elsewhere" })},
		{"unknown host", live, seats, func(c *sharedRecoveryCase) {
			c.s.Agents["source"].Agent.HostID, c.s.Agents["survivor"].Agent.HostID = "", ""
		}},
		{"privileged source", live, seats, source(func(a *Agent) { a.Role = RoleCoordinator })},
		{"source with a grant", live, seats, source(func(a *Agent) { a.Permissions = []string{"adopt"} })},
		{"source has a parent", live, family, source(func(a *Agent) { a.Parent = "lead" })},
		{"survivor has a parent", live, family, survivor(func(a *Agent) { a.Parent = "source" })},
		{"child in the same process", live, family, func(c *sharedRecoveryCase) {
			c.s.Agents["child"] = &Agent{
				ID: "child", Parent: "source", Status: StatusActive, PID: 4242, ProcStart: 99,
				Agent: &AgentInfo{HostID: "h"},
			}
		}},
		{"open declaration", live, "open declarations", source(func(a *Agent) { a.Slots["s1"] = Slot{ID: "s1"} })},
		{"open claim", live, "open claims", func(c *sharedRecoveryCase) {
			c.s.Claims = append(c.s.Claims, &Claim{Agent: "source"})
		}},
		{"no opening on record", live, order, source(func(a *Agent) { a.SeatHold = nil })},
		{"survivor opening not on record", live, order, survivor(func(a *Agent) { a.SeatHold = nil })},
		{"source opened last", live, order, source(func(a *Agent) { a.SeatHold.Serial = 6 })},
		{"process not observed", live, process, evidence(func(e *MergeEvidence) { e.Known = false })},
		{"process gone", live, process, evidence(func(e *MergeEvidence) { e.Live = false })},
		{"evidence about another seat", live, process, evidence(func(e *MergeEvidence) { e.Source = "lead" })},
		{"evidence about an earlier incarnation", live, process, evidence(func(e *MergeEvidence) { e.Created = 9 })},
		{"survivor in another process", live, process, survivor(func(a *Agent) { a.PID = 4243 })},
		{"reused process number", live, process, survivor(func(a *Agent) { a.ProcStart = 100 })},
		{"no observation window", live, window, func(c *sharedRecoveryCase) { c.op.SharedRecoveryWindow = nil }},
		{"window without a start", live, window, func(c *sharedRecoveryCase) {
			c.op.SharedRecoveryWindow.Since = time.Time{}
		}},
		{"window one moment short", live, window, func(c *sharedRecoveryCase) {
			c.op.SharedRecoveryWindow.ObservedAt = c.op.SharedRecoveryWindow.ObservedAt.Add(-1)
		}},
		{"source reopened during the window", live, window, func(c *sharedRecoveryCase) {
			c.op.SharedRecoveryWindow.SourceOpened = 3
		}},
		{"survivor reopened during the window", live, window, func(c *sharedRecoveryCase) {
			c.op.SharedRecoveryWindow.SurvivorOpened = 4
		}},
		{"proposer is no coordinator", forbidden, consent, lead(func(a *Agent) { a.Role = RoleMember })},
		{"proposer retired", forbidden, consent, lead(func(a *Agent) { a.Status = StatusClosed })},
		{"proposer runs the source", forbidden, consent, func(c *sharedRecoveryCase) {
			c.s.Agents["lead"].RegisteredFrom = "one-session"
			c.s.Agents["source"].RegisteredFrom = "one-session"
		}},
		{"proposer shares the survivor's session", forbidden, consent, lead(func(a *Agent) {
			a.CurrentSession = "survivor-session"
		})},
		{"coordinator replaced since the proposal", forbidden, consent, lead(func(a *Agent) { a.CreatedSerial = 30 })},
		{"source replaced since the proposal", forbidden, consent, source(func(a *Agent) { a.CreatedSerial = 31 })},
		{"survivor replaced since the proposal", forbidden, consent, survivor(func(a *Agent) { a.CreatedSerial = 32 })},
		{"decision by another seat", forbidden, consent, func(c *sharedRecoveryCase) { c.op.RecoveryActor.ID = "source" }},
		{"decision without coordinator authority", forbidden, consent, func(c *sharedRecoveryCase) {
			c.op.RecoveryActor.Authority = "self"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newSharedRecoveryCase(t)
			tc.change(c)
			requireRecoveryRefusal(t, c.s.Admit(c.op), tc.code, tc.text)
		})
	}
}

// A child that has left, or that runs in a different process, holds nothing
// the move could strand.
func TestSharedProcessRecoveryIgnoresUnrelatedChildren(t *testing.T) {
	for name, child := range map[string]*Agent{
		"retired":       {ID: "child", Parent: "source", Status: StatusClosed, PID: 4242, ProcStart: 99, Agent: &AgentInfo{HostID: "h"}},
		"other process": {ID: "child", Parent: "source", Status: StatusActive, PID: 7, ProcStart: 7, Agent: &AgentInfo{HostID: "h"}},
	} {
		t.Run(name, func(t *testing.T) {
			c := newSharedRecoveryCase(t)
			c.s.Agents["child"] = child
			if err := c.s.Admit(c.op); err != nil {
				t.Fatalf("unrelated child blocked the recovery: %v", err)
			}
		})
	}
}

func TestSharedProcessRecoveryKeepsTheCapacityLimits(t *testing.T) {
	c := newSharedRecoveryCase(t)
	inherited := map[string]InheritedDeclaration{}
	for i := range c.s.InheritedDeclarationLimit() + 1 {
		inherited[fmt.Sprint("inherited:", i)] = InheritedDeclaration{Source: "earlier", SourceCreated: 1}
	}
	c.s.Agents["survivor"].InheritedDeclarations = inherited
	requireRecoveryRefusal(t, c.s.Admit(c.op), "E_RECOVERY_HISTORY_FULL", "inherited declarations")
}

func TestSharedRecoveryDataIsFoundOnlyByItsFence(t *testing.T) {
	c := newSharedRecoveryCase(t)
	if !c.s.HasSharedRecoveryData() {
		t.Fatal("a recorded shared-process request was not found")
	}
	request := c.s.Messages[10].Recovery
	request.Fence = c.s.CurrentRecoveryFence(&RecoveryRequest{From: "source", Into: "survivor"}, "lead", 0)
	if c.s.HasSharedRecoveryData() || (*RecoveryRequest)(nil).UsesSharedRecoveryFence() {
		t.Fatal("ordinary recovery was taken for shared-process recovery")
	}
}
