// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestStalledWorkAdmissionAndDelivery(t *testing.T) {
	f := newStalledWorkScenario(t)
	const host = "worker-host"
	observedAt := t0.Add(time.Hour)
	observed := Op{
		Kind: OpStalledWorkObserved, StalledWorker: "worker", SessionID: "worker-session",
		StalledWorkerHost: host, DeclarationSerial: f.version,
	}
	before := f.state.Serial
	result, events := f.apply(t, observed, observedAt)
	if result["ok"] != true || events == nil || f.state.Serial != before+1 || len(f.state.Messages) != 0 {
		t.Fatalf("the tokenless observation must commit without sending mail: %v, %v", result, events)
	}
	pending := StalledWorkNotice{
		DeclarationSerial: f.version, Session: observed.SessionID, Host: host, ObservedAt: observedAt,
	}
	f.requireNotice(t, pending)
	for _, version := range []uint64{f.version, f.earlier} {
		repeat := observed
		repeat.DeclarationSerial = version
		f.requireDedup(t, repeat, observedAt.Add(time.Minute), pending)
	}

	notice := f.notification()
	notice.StalledWorkerHost = host
	notifiedAt := observedAt.Add(2 * time.Minute)
	before = f.state.Serial
	result, events = f.apply(t, notice, notifiedAt)
	serial, _ := result["msg_serial"].(uint64)
	if serial != before+1 || f.state.Serial != serial || len(events) != 1 || events[0].Type != "message.sent" {
		t.Fatalf("the notification must commit one send at one serial: %v, %v", result, events)
	}
	mail := f.state.Messages[serial]
	if mail == nil || mail.Type != MsgNotify || mail.From != "reporter" ||
		mail.To != notice.To || mail.Body != notice.Body {
		t.Fatalf("unexpected coordinator mail: %+v", mail)
	}
	sent := pending
	sent.NoticeSerial = serial
	f.requireNotice(t, sent)
	for _, version := range []uint64{f.version, f.earlier} {
		repeat := notice
		repeat.DeclarationSerial = version
		f.requireDedup(t, repeat, notifiedAt.Add(time.Minute), sent)
	}
}

func TestStalledWorkAdmissionRejectsInvalidNotice(t *testing.T) {
	f := newStalledWorkScenario(t)
	oversized := strings.Repeat("x", f.state.Limits.MaxBodyBytes+1)
	for _, tc := range []struct {
		name, code string
		change     func(*Op)
	}{
		{"missing actor", "E_FORBIDDEN", func(op *Op) { op.Token = "" }},
		{"ordinary actor", "E_FORBIDDEN", func(op *Op) { op.Token = "member-token" }},
		{"non-coordinator recipient", "E_BAD_STALL_NOTICE", func(op *Op) { op.To = "member" }},
		{"self recipient", "E_BAD_STALL_NOTICE", func(op *Op) { op.To = "worker" }},
		{"empty body", "E_BAD_STALL_NOTICE", func(op *Op) { op.Body = "" }},
		{"oversized body", "E_BAD_STALL_NOTICE", func(op *Op) { op.Body = oversized }},
		{"non-current session", "E_BAD_STALL_NOTICE", func(op *Op) { op.SessionID = "other-session" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := f.notification()
			tc.change(&op)
			f.requireRefusal(t, op, tc.code)
		})
	}
	f.apply(t, Op{Kind: OpSignOff, Token: "worker-token"}, t0.Add(time.Minute))
	if !f.state.Agents["worker"].Retired() {
		t.Fatal("setup must retire the worker")
	}
	f.requireRefusal(t, f.notification(), "E_BAD_STALL_NOTICE")
}

type stalledWorkScenario struct {
	state            *State
	earlier, version uint64
}

func newStalledWorkScenario(t *testing.T) stalledWorkScenario {
	t.Helper()
	f := stalledWorkScenario{state: NewState("stalled-work", DefaultLimits())}
	for _, id := range []string{"worker", "lead", "member", "reporter"} {
		nonce := id + "-nonce"
		daemonReporter := id == "reporter"
		if daemonReporter {
			nonce = DibsNonce
		}
		f.apply(t, Op{
			Kind: OpRegister, Name: id, NewToken: id + "-token", Nonce: nonce,
			SessionID: id + "-session", AgentKind: KindPersistent, HumanMint: daemonReporter,
		}, t0)
		f.apply(t, Op{Kind: OpAckBoard, Token: id + "-token"}, t0)
	}
	for _, id := range []string{"lead", "worker"} {
		f.apply(t, Op{Kind: OpGrantRole, To: id, Mode: RoleCoordinator}, t0)
	}
	f.apply(t, Op{Kind: OpSetSlot, Token: "worker-token", SlotID: "s1", Text: "start work"}, t0)
	f.earlier = f.state.Serial
	f.apply(t, Op{Kind: OpSetSlot, Token: "worker-token", SlotID: "s1", Text: "finish work"}, t0.Add(time.Second))
	f.version = f.state.Serial
	return f
}

func (f stalledWorkScenario) notification() Op {
	return Op{
		Kind: OpStalledWorkNotified, Token: "reporter-token", To: "lead", MsgType: MsgNotify,
		StalledWorker: "worker", SessionID: "worker-session", DeclarationSerial: f.version,
		Body: "Declared work for worker is stalled", MailboxCapacity: true,
	}
}

func (f stalledWorkScenario) apply(t *testing.T, op Op, at time.Time) (Result, []Event) {
	t.Helper()
	if err := f.state.Admit(&op); err != nil {
		t.Fatalf("admit %s: %v", op.Kind, err)
	}
	result, events, err := f.state.Apply(&op, at)
	if err != nil {
		t.Fatalf("apply %s: %v", op.Kind, err)
	}
	return result, events
}

func (f stalledWorkScenario) requireNotice(t *testing.T, want StalledWorkNotice) {
	t.Helper()
	if got := f.state.Agents["worker"].StalledWorkNotice; got == nil || *got != want {
		t.Fatalf("stall notice = %+v, want %+v", got, want)
	}
}

func (f stalledWorkScenario) requireDedup(t *testing.T, op Op, at time.Time, want StalledWorkNotice) {
	t.Helper()
	before, mail := f.state.Serial, len(f.state.Messages)
	result, events := f.apply(t, op, at)
	if result["deduplicated"] != true || events != nil || f.state.Serial != before || len(f.state.Messages) != mail {
		t.Fatalf("work version %d must deduplicate without a transition: %v, %v", op.DeclarationSerial, result, events)
	}
	if op.Kind == OpStalledWorkNotified && result["msg_serial"] != want.NoticeSerial {
		t.Fatalf("duplicate must return the original receipt: %v", result)
	}
	f.requireNotice(t, want)
}

func (f stalledWorkScenario) requireRefusal(t *testing.T, op Op, code string) {
	t.Helper()
	before := f.state.Serial
	err := f.state.Admit(&op)
	var fault *Error
	if !errors.As(err, &fault) || fault.Code != code {
		t.Fatalf("admission error = %v, want %s", err, code)
	}
	if f.state.Serial != before || len(f.state.Messages) != 0 || f.state.Agents["worker"].StalledWorkNotice != nil {
		t.Fatal("admission refusal changed the board")
	}
}
