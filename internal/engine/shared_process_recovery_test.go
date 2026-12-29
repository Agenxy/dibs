// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"errors"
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
		time.Sleep(core.DefaultLimits().IdleTTL)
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
		if _, err := board.e.Inbox(board.ctx, board.original); err == nil {
			t.Fatal("original credential still opened the mailbox after recovery")
		}
	})
}

func TestSharedProcessRecoveryRechecksSourceContactAtConsent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		board := newSharedRecoveryBoard(t)
		time.Sleep(core.DefaultLimits().IdleTTL)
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

type sharedRecoveryBoard struct {
	e                           *Engine
	ctx                         context.Context
	original, replacement, lead string
	mail                        uint64
}

func newSharedRecoveryBoard(t *testing.T) sharedRecoveryBoard {
	t.Helper()
	e, ctx := newEconomyNoteEngine(t, mergeForkProber{})
	register := func(id string, pid int) string {
		token := contactReplayDo(t, e, ctx, &core.Op{
			Kind: core.OpRegister, Name: id, Nonce: "credential-for-" + id,
			AgentKind: core.KindPersistent, SessionID: id + "-session", PID: pid, ProcStart: 5000,
			Agent: &core.AgentInfo{HostID: e.HostID(), Harness: "Claude Code", Surface: "claude-desktop"},
		})["token"].(string)
		contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpAckBoard, Token: token})
		return token
	}
	lead := register("lead", 505)
	if _, err := e.GrantRole(ctx, "lead", core.RoleCoordinator); err != nil {
		t.Fatal("setup grant:", err)
	}
	original := register("original", sharedForkPID)
	time.Sleep(time.Second)
	replacement := register("replacement", sharedForkPID)
	mail := contactReplayDo(t, e, ctx, &core.Op{
		Kind: core.OpSendMessage, Token: lead, To: "original", MsgType: core.MsgNotify, Body: "mail to retain",
	})["msg_serial"].(uint64)
	onLoop(t, ctx, e, func(s *core.State) {
		a, b := s.Agents["original"], s.Agents["replacement"]
		if a == nil || b == nil || a.Status != core.StatusActive || b.Status != core.StatusActive ||
			a.PID != b.PID || a.ProcStart != b.ProcStart || a.SeatHold == nil || b.SeatHold == nil ||
			a.SeatHold.Serial >= b.SeatHold.Serial {
			t.Fatal("setup must have distinct active rows, the same recorded process, and ordered openings")
		}
	})
	return sharedRecoveryBoard{e: e, ctx: ctx, original: original, replacement: replacement, lead: lead, mail: mail}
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
