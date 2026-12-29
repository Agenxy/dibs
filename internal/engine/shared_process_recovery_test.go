// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestSharedProcessRecoveryRequiresObservationAndSurvivorConsent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		board := newSharedRecoveryBoard(t)
		if _, err := board.preview(); !hasRecoveryHint(err, "remaining") {
			t.Errorf("preview before the full observation window should state the time remaining: %v", err)
		}
		<-time.After(sharedRecoveryTTL - time.Second)
		// A real lifecycle hook proves process activity, but it did not use A's credential.
		if _, err := board.e.HookPollFrom(board.ctx, "original-session", "UserPromptSubmit", "", board.e.HostID(), false, false); err != nil {
			t.Fatalf("setup session activity: %v", err)
		}
		onLoop(t, board.ctx, board.e, func(s *core.State) {
			if _, source := board.e.lastEvidenceWithSource(s.Agents["original"]); source != "activity" {
				t.Errorf("setup expected shared-process activity, got %s", source)
			}
		})
		<-time.After(time.Second)
		onLoop(t, board.ctx, board.e, func(s *core.State) {
			a, b := s.Agents["original"], s.Agents["replacement"]
			if a.PID != b.PID || a.ProcStart != b.ProcStart || a.SeatStatus()["session_route"] != "closed" ||
				b.SeatStatus()["session_route"] != "closed" {
				t.Fatal("setup: expected closed session routes for the two seats on one process")
			}
		})
		plan, err := board.preview()
		if err != nil {
			t.Fatalf("preview after a full idle window on a verified shared process: %v", err)
		}
		if plan["mode"] != "recovery_request" || plan["approval_by"] != "replacement" {
			t.Fatalf("preview must require consent from the replacement: %v", plan)
		}
		serial := board.propose(t, plan)
		board.requireMailOwner(t, "original")
		// The survivor can read the board before approving without invalidating its consent.
		contactReplayDo(t, board.e, board.ctx, &core.Op{Kind: core.OpAckBoard, Token: board.replacement})
		if err := board.approve(serial); err != nil {
			t.Fatalf("survivor approval: %v", err)
		}
		board.requireMailOwner(t, "replacement")
		board.requireRecordedDecision(t, serial)
		replayed := board.replay(t)
		if replayed.Messages[board.mail].To != "replacement" || replayed.Agents["original"].MergedInto != "replacement" {
			t.Fatal("recorded approval did not move the mailbox on replay")
		}
		if _, err := board.e.Inbox(board.ctx, board.original); err == nil {
			t.Fatal("original credential still opened the mailbox after recovery")
		}
	})
}

func TestSharedProcessRecoveryRechecksSourceContactAtConsent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		board := newSharedRecoveryBoard(t)
		<-time.After(sharedRecoveryTTL)
		plan, err := board.preview()
		if err != nil {
			t.Fatalf("preview after idle window: %v", err)
		}
		serial := board.propose(t, plan)
		if _, err := board.e.Inbox(board.ctx, board.original); err != nil {
			t.Fatalf("setup source contact: %v", err)
		}
		if err := board.approve(serial); !hasRecoveryHint(err, "remaining") {
			t.Fatalf("approval must refuse after source contact and give the remaining time: %v", err)
		}
		board.requireMailOwner(t, "original")
	})
}

func hasRecoveryHint(err error, part string) bool {
	var fault *core.Error
	return errors.As(err, &fault) && strings.Contains(fault.Hint, part)
}

const sharedRecoveryTTL = 20 * time.Second

type sharedRecoveryBoard struct {
	e                           *Engine
	ctx                         context.Context
	original, replacement, lead string
	mail                        uint64
	ledger                      *sharedRecoveryLedger
}

type sharedRecoveryLedger struct {
	records [][]byte
	times   []time.Time
}

func (l *sharedRecoveryLedger) Append(_ uint64, now time.Time, op *core.Op) error {
	record, err := json.Marshal(op)
	if err != nil {
		return err
	}
	l.records = append(l.records, record)
	l.times = append(l.times, now)
	return nil
}

func (b sharedRecoveryBoard) replay(t *testing.T) *core.State {
	t.Helper()
	replay := core.NewState(b.e.HostID(), sharedRecoveryLimits())
	onLoop(t, b.ctx, b.e, func(st *core.State) {
		for i, record := range b.ledger.records {
			var op core.Op
			if err := json.Unmarshal(record, &op); err != nil {
				t.Fatal("decode recorded op:", err)
			}
			if _, _, err := replay.Apply(&op, b.ledger.times[i]); err != nil {
				t.Fatalf("replay %s at index %d: %v", op.Kind, i, err)
			}
		}
		if replay.Serial != st.Serial {
			t.Fatalf("replay serial %d differs from running writer %d", replay.Serial, st.Serial)
		}
	})
	return replay
}

func (b sharedRecoveryBoard) requireRecordedDecision(t *testing.T, request uint64) {
	t.Helper()
	onLoop(t, b.ctx, b.e, func(_ *core.State) {
		var fenced, proposed, approved bool
		for _, record := range b.ledger.records {
			var op core.Op
			if err := json.Unmarshal(record, &op); err != nil {
				t.Fatal(err)
			}
			fenced = fenced || slices.Contains(op.RequiredFeatures, core.FeatureSharedProcessRecovery)
			if op.Recovery.UsesSharedRecoveryFence() {
				if !fenced {
					t.Fatal("proposal was written before its reader requirement")
				}
				proposed = true
			}
			if op.Kind == core.OpRespond && op.MsgSerial == request {
				if op.RecoveryActor == nil || op.RecoveryActor.Evidence.PID != sharedForkPID ||
					op.RecoveryActor.Evidence.ProcStart != 5000 || op.SharedRecoveryWindow == nil ||
					op.SharedRecoveryWindow.ObservedAt.Sub(op.SharedRecoveryWindow.Since) < sharedRecoveryTTL {
					t.Fatal("recorded approval lacks the verified process or observation interval")
				}
				approved = true
			}
		}
		if !proposed || !approved {
			t.Fatal("ledger is missing the typed proposal or approval")
		}
	})
}

func sharedRecoveryLimits() core.Limits {
	limits := core.DefaultLimits()
	limits.IdleTTL = sharedRecoveryTTL
	return limits
}

func runSharedRecoveryEngine(t *testing.T, st *core.State, ledger *sharedRecoveryLedger) (*Engine, context.Context) {
	t.Helper()
	e := New(st, ledger, mergeForkProber{})
	e.SetHumanNotifier(noContactDesktop{})
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { e.Run(ctx); close(stopped) }()
	t.Cleanup(func() { cancel(); <-stopped })
	return e, ctx
}

func newSharedRecoveryBoard(t *testing.T, edits ...func(*core.Op)) sharedRecoveryBoard {
	t.Helper()
	ledger := &sharedRecoveryLedger{}
	e, ctx := runSharedRecoveryEngine(t, core.NewState("shared-recovery", sharedRecoveryLimits()), ledger)
	register := func(id string, pid int) string {
		op := &core.Op{
			Kind: core.OpRegister, Name: id, Nonce: "credential-for-" + id,
			AgentKind: core.KindPersistent, SessionID: id + "-session", PID: pid, ProcStart: 5000,
			Agent: &core.AgentInfo{HostID: e.HostID(), Harness: "Claude Code", Surface: "claude-desktop"},
		}
		for _, edit := range edits {
			edit(op)
		}
		token := contactReplayDo(t, e, ctx, op)["token"].(string)
		contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpAckBoard, Token: token})
		return token
	}
	lead := register("lead", 505)
	if _, err := e.GrantRole(ctx, "lead", core.RoleCoordinator); err != nil {
		t.Fatal("setup grant:", err)
	}
	original := register("original", sharedForkPID)
	<-time.After(time.Second)
	replacement := register("replacement", sharedForkPID)
	mail := contactReplayDo(t, e, ctx, &core.Op{
		Kind: core.OpSendMessage, Token: lead, To: "original", MsgType: core.MsgNotify, Body: "mail to retain",
	})["msg_serial"].(uint64)
	onLoop(t, ctx, e, func(s *core.State) {
		a, b := s.Agents["original"], s.Agents["replacement"]
		if a == nil || b == nil || a.Status != core.StatusActive || b.Status != core.StatusActive ||
			a.SeatHold == nil || b.SeatHold == nil ||
			a.SeatHold.Serial >= b.SeatHold.Serial {
			t.Fatal("setup must have distinct active rows, the same recorded process, and ordered openings")
		}
	})
	return sharedRecoveryBoard{e: e, ctx: ctx, original: original, replacement: replacement, lead: lead, mail: mail, ledger: ledger}
}

func (b sharedRecoveryBoard) preview() (core.Result, error) {
	return b.e.MergeAgents(b.ctx, b.lead, "original", "replacement", MergeOptions{DryRun: true})
}

func (b sharedRecoveryBoard) propose(t *testing.T, plan core.Result) uint64 {
	t.Helper()
	res, err := b.e.MergeAgents(b.ctx, b.lead, "original", "replacement", MergeOptions{Fence: plan["fence"].(string)})
	if err != nil {
		t.Fatal("coordinator proposal:", err)
	}
	return res["msg_serial"].(uint64)
}

func (b sharedRecoveryBoard) approve(serial uint64) error {
	_, err := b.e.Do(b.ctx, &core.Op{Kind: core.OpRespond, Token: b.replacement, MsgSerial: serial, Disposition: "approve"})
	return err
}

func (b sharedRecoveryBoard) requireMailOwner(t *testing.T, id string) {
	t.Helper()
	onLoop(t, b.ctx, b.e, func(s *core.State) {
		if m := s.Messages[b.mail]; m == nil || m.To != id {
			t.Fatalf("mail should belong to %s: %v", id, m)
		}
	})
}

func TestSharedProcessRecoveryRejectsUnsafePairs(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		edit          func(*core.Op)
		work          string
	}{
		{name: "different process", message: "same live local process", edit: func(op *core.Op) {
			if op.Name == "replacement" {
				op.PID++
			}
		}},
		{name: "stale process start", message: "same live local process", edit: func(op *core.Op) {
			if op.Name != "lead" {
				op.ProcStart--
			}
		}},
		{name: "matching remote host", message: "same live local process", edit: func(op *core.Op) {
			if op.Name != "lead" {
				op.Agent.HostID = "remote"
			}
		}},
		{name: "declared child", message: "parent or child relationship", edit: func(op *core.Op) {
			if op.Name == "replacement" {
				op.Parent = "original"
			}
		}},
		{name: "declared parent", message: "parent or child relationship", edit: func(op *core.Op) {
			if op.Name == "original" {
				op.Parent = "replacement"
			}
		}},
		{name: "open declaration", work: core.OpSetSlot, message: "open declarations"},
		{name: "open claim", work: core.OpClaim, message: "open claims"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var edits []func(*core.Op)
				if tc.edit != nil {
					edits = append(edits, tc.edit)
				}
				b := newSharedRecoveryBoard(t, edits...)
				if tc.work != "" {
					contactReplayDo(t, b.e, b.ctx, &core.Op{
						Kind: tc.work, Token: b.original, Text: "open declaration", Path: t.TempDir(), Mode: core.ClaimExclusive,
					})
				}
				if _, err := b.preview(); err == nil || !strings.Contains(err.Error(), tc.message) {
					t.Fatalf("want refusal with %q, got %v", tc.message, err)
				}
				b.requireMailOwner(t, "original")
			})
		})
	}
}

func TestSharedProcessRecoveryRestartsTheObservationWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newSharedRecoveryBoard(t)
		<-time.After(sharedRecoveryTTL)
		plan, err := b.preview()
		if err != nil {
			t.Fatal("initial preview:", err)
		}
		request := b.propose(t, plan)
		replay := b.replay(t)
		b.ledger = &sharedRecoveryLedger{}
		b.e, b.ctx = runSharedRecoveryEngine(t, replay, b.ledger)

		if err := b.approve(request); !hasRecoveryHint(err, "remaining") {
			t.Fatalf("approval after daemon restart should require a new full window: %v", err)
		}
		b.requireMailOwner(t, "original")
		<-time.After(sharedRecoveryTTL)
		if _, err := b.preview(); err != nil {
			t.Fatal("preview after full post-restart observation:", err)
		}
		if err := b.approve(request); err != nil {
			t.Fatal("approval after full post-restart observation:", err)
		}
		b.requireMailOwner(t, "replacement")
	})
}

func TestSharedProcessRecoveryCannotUseExistingDirectRoutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newSharedRecoveryBoard(t)
		<-time.After(sharedRecoveryTTL)
		if _, err := b.e.RecoverAgent(b.ctx, b.replacement, "original", MergeOptions{DryRun: true}); !hasRecoveryHint(err, "coordinator") {
			t.Fatalf("survivor must use coordinator preview: %v", err)
		}
		if _, err := b.e.MergeAgents(b.ctx, b.replacement, "original", "replacement", MergeOptions{DryRun: true}); err == nil {
			t.Fatal("ordinary member preview opened the exception")
		}
		if _, err := b.e.MergeAgents(b.ctx, b.lead, "original", "replacement", MergeOptions{}); err == nil {
			t.Fatal("direct coordinator call moved an active mailbox")
		}
		if _, err := b.e.Do(b.ctx, &core.Op{
			Kind: core.OpAdoptAgent, Token: b.lead, To: "original", Space: "replacement",
		}); !hasRecoveryHint(err, "merge_agents") {
			t.Fatalf("direct adoption must point to coordinator preview: %v", err)
		}
		adopt := contactReplayDo(t, b.e, b.ctx, &core.Op{
			Kind: core.OpSendMessage, Token: b.replacement, To: "lead", MsgType: core.MsgRequest,
			Body: "adopt the existing mailbox", Adopt: "original",
		})["msg_serial"].(uint64)
		if _, err := b.e.Do(b.ctx, &core.Op{
			Kind: core.OpRespond, Token: b.lead, MsgSerial: adopt, Disposition: "approve",
		}); !hasRecoveryHint(err, "merge_agents") {
			t.Fatalf("adoption approval must point to coordinator preview: %v", err)
		}
		b.requireMailOwner(t, "original")
	})
}

func TestSharedProcessRecoveryRefusesIfSourceOpensAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newSharedRecoveryBoard(t)
		<-time.After(sharedRecoveryTTL)
		plan, err := b.preview()
		if err != nil {
			t.Fatal("setup preview:", err)
		}
		request := b.propose(t, plan)
		contactReplayDo(t, b.e, b.ctx, &core.Op{
			Kind: core.OpResume, Nonce: "credential-for-original", ResumeID: "fresh-original",
			PID: sharedForkPID, SessionID: "original-session",
		})
		if err := b.approve(request); err == nil || !strings.Contains(err.Error(), "survivor opened after") {
			t.Fatalf("approval should refuse a reopened source: %v", err)
		}
		b.requireMailOwner(t, "original")
	})
}

func TestSharedProcessRecoveryObserverResetsOnlyItsPrivateClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newSharedRecoveryBoard(t)
		var last time.Time
		var source string
		onLoop(t, b.ctx, b.e, func(s *core.State) {
			last, source = b.e.lastEvidenceWithSource(s.Agents["original"])
		})
		<-time.After(sharedRecoveryTTL / 2)
		if status, err := b.e.SeatStatus(b.ctx, b.original, "original"); err != nil || status["agent_id"] != "original" {
			t.Fatalf("setup observing read must authenticate as source: %v %v", status, err)
		}
		onLoop(t, b.ctx, b.e, func(s *core.State) {
			at, kind := b.e.lastEvidenceWithSource(s.Agents["original"])
			if !at.Equal(last) || kind != source {
				t.Errorf("observer changed public last contact from %v/%s to %v/%s", last, source, at, kind)
			}
		})
		<-time.After(sharedRecoveryTTL / 2)
		if _, err := b.preview(); !hasRecoveryHint(err, "remaining") {
			t.Errorf("observing read must reset the private recovery clock: %v", err)
		}
		<-time.After(sharedRecoveryTTL / 2)
		if _, err := b.preview(); err != nil {
			t.Fatalf("recovery should be eligible after a full window from the observing read: %v", err)
		}
	})
}

func TestSharedProcessRecoveryRefusesDeclaredSiblings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newSharedRecoveryBoard(t, func(op *core.Op) {
			if op.Name != "lead" {
				op.Parent = "lead"
			}
		})
		onLoop(t, b.ctx, b.e, func(s *core.State) {
			if s.Agents["original"].Parent != "lead" || s.Agents["replacement"].Parent != "lead" {
				t.Fatal("setup did not register both children of the same parent")
			}
		})
		<-time.After(sharedRecoveryTTL)
		if _, err := b.preview(); err == nil {
			t.Fatal("co-process sibling mailboxes must stay separate")
		}
	})
}

func TestSharedProcessRecoveryRefusesParentOfAnotherLiveRow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newSharedRecoveryBoard(t)
		contactReplayDo(t, b.e, b.ctx, &core.Op{
			Kind: core.OpRegister, Name: "other-child", Nonce: "other-child-key", Parent: "original",
			AgentKind: core.KindPersistent, SessionID: "other-child-session", PID: sharedForkPID, ProcStart: 5000,
			Agent: &core.AgentInfo{HostID: b.e.HostID(), Harness: "Claude Code", Surface: "claude-desktop"},
		})
		onLoop(t, b.ctx, b.e, func(s *core.State) {
			if child := s.Agents["other-child"]; child.Parent != "original" || child.Status != core.StatusActive {
				t.Fatal("setup did not register an active child outside the recovery pair")
			}
		})
		<-time.After(sharedRecoveryTTL)
		if _, err := b.preview(); err == nil {
			t.Fatal("an active child in the same process blocks recovery of its declared parent")
		}
	})
}
