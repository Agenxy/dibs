// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mailhistory

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// Classification is a static property. A new core operation must make an
// explicit mail-scope decision before it can pass the repository gate.
func TestEveryCoreOpHasExplicitHistoryCaptureScope(t *testing.T) {
	files, err := filepath.Glob("../core/*.go")
	if err != nil || len(files) == 0 {
		t.Fatal("setup: core sources:", err)
	}
	count := 0
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal("setup: core syntax:", err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			spec, ok := node.(*ast.ValueSpec)
			if !ok {
				return true
			}
			for n, name := range spec.Names {
				if !strings.HasPrefix(name.Name, "Op") {
					continue
				}
				if n >= len(spec.Values) {
					t.Fatalf("operation %s has no explicit literal", name.Name)
				}
				literal, ok := spec.Values[n].(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					t.Fatalf("operation %s is not an explicit string literal", name.Name)
				}
				kind, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatal("setup: operation literal:", err)
				}
				count++
				if _, known := scopeOf(kind); !known {
					t.Errorf("core %s=%q has no explicit history capture scope", name.Name, kind)
				}
			}
			return true
		})
	}
	if count < 50 {
		t.Fatal("setup: incomplete operation inventory:", count)
	}
}

func scopeApply(t *testing.T, st *core.State, op *core.Op) core.Result {
	t.Helper()
	res, _, err := st.Apply(op, time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal("setup: real fold:", op.Kind, err)
	}
	return res
}

func scopeState(t *testing.T) *core.State {
	t.Helper()
	st := core.NewState("scope-fixture", core.DefaultLimits())
	for _, id := range []string{"sender", "a", "b"} {
		scopeApply(t, st, &core.Op{Kind: core.OpRegister, Name: id, NewToken: id + "-token", Nonce: id + "-nonce", PID: 1, AgentKind: core.KindPersistent})
		scopeApply(t, st, &core.Op{Kind: core.OpAckBoard, Token: id + "-token"})
	}
	for n := 0; n < 20; n++ {
		for _, to := range []string{"a", "b"} {
			scopeApply(t, st, &core.Op{Kind: core.OpSendMessage, Token: "sender-token", To: to, MsgType: core.MsgNotify, Body: "live scope evidence"})
		}
	}
	return st
}

// Compare the whole canonical board after the actual fold. The captured set
// must cover every changed pre-existing message, and the new-send marker must
// cover a birth. Narrowing is checked against state, never a guessed event list.
func assertScopeCoverage(t *testing.T, st *core.State, op *core.Op, want int) {
	t.Helper()
	previous := make(map[uint64]Metadata, len(st.Messages))
	for n, m := range st.Messages {
		previous[n] = stateMetadata(st, m)
	}
	var scratch Snapshot
	before := Capture(st, op, &scratch)
	if len(before.Mail) != want {
		t.Fatalf("scope copied %d rows, wanted %d", len(before.Mail), want)
	}
	scopeApply(t, st, op)
	for n, old := range previous {
		m := st.Messages[n]
		if m != nil && stateMetadata(st, m) == old {
			continue
		}
		if got, ok := before.Mail[n]; !ok || got != old {
			t.Errorf("changed message %d was absent or wrong in snapshot", n)
		}
	}
	for n := range st.Messages {
		if _, existed := previous[n]; !existed && !before.all && before.newMessage != n {
			t.Errorf("new message %d was outside scoped after-set", n)
		}
	}
}

func TestCaptureScopesCoverActualCanonicalChanges(t *testing.T) {
	t.Run("reader-requirement", func(t *testing.T) {
		assertScopeCoverage(t, scopeState(t), &core.Op{
			Kind:    core.OpRequireV17Features,
			AgentID: "sender", RequiredFeatures: []string{core.FeatureMailboxRecovery},
		}, 0)
	})
	t.Run("none", func(t *testing.T) {
		assertScopeCoverage(t, scopeState(t), &core.Op{Kind: core.OpActivityCheckpoint, Token: "sender-token"}, 0)
	})
	t.Run("credential-rotation", func(t *testing.T) {
		st := scopeState(t)
		assertScopeCoverage(t, st, &core.Op{
			Kind: core.OpRotateAgentCredentials, Token: "a-token", To: "a",
			NewToken: strings.Repeat("b", 64), MintedNonce: strings.Repeat("c", 64),
		}, 0)
		if st.Agents["a"].CredentialGeneration != 1 {
			t.Fatal("fixture did not rotate the credentials")
		}
	})
	t.Run("antigravity-binding", func(t *testing.T) {
		const conversation = "01a10520-0000-7000-8000-000000000093"
		st := scopeState(t)
		scopeApply(t, st, &core.Op{Kind: core.OpBindSession, Token: "a-token", SessionID: conversation})
		assertScopeCoverage(t, st, &core.Op{
			Kind: core.OpAntigravityBinding, Token: "a-token", SessionID: conversation,
		}, 0)
		if st.Agents["a"].AntigravityBindingSerial == 0 {
			t.Fatal("fixture did not record an Antigravity binding")
		}
	})
	t.Run("session-process-refresh", func(t *testing.T) {
		assertScopeCoverage(t, scopeState(t), &core.Op{
			Kind: core.OpRefreshSessionProcess, Token: "a-token", SessionID: "new-session", PID: 42, ProcStart: 1000,
		}, 0)
	})
	t.Run("mailbox", func(t *testing.T) {
		assertScopeCoverage(t, scopeState(t), &core.Op{Kind: core.OpAckBoard, Token: "a-token"}, 20)
	})
	t.Run("send-birth", func(t *testing.T) {
		assertScopeCoverage(t, scopeState(t), &core.Op{Kind: core.OpSendMessage, Token: "sender-token", To: "a", MsgType: core.MsgNotify, Body: "birth"}, 20)
	})
	t.Run("point", func(t *testing.T) {
		assertScopeCoverage(t, scopeState(t), &core.Op{Kind: core.OpAckMessage, Token: "a-token", MsgSerial: 7}, 1)
	})
	t.Run("listed", func(t *testing.T) {
		assertScopeCoverage(t, scopeState(t), &core.Op{Kind: core.OpMarkDelivered, MsgSerials: []uint64{7, 9}}, 2)
	})
	t.Run("full", func(t *testing.T) {
		st := scopeState(t)
		scopeApply(t, st, &core.Op{Kind: core.OpSendMessage, Token: "sender-token", To: "a", MsgType: core.MsgQuestion, Body: "must expire on departure"})
		assertScopeCoverage(t, st, &core.Op{Kind: core.OpSignOff, Token: "a-token"}, 41)
	})
}

func TestReaderRequirementDoesNotAttributeParticipantHistory(t *testing.T) {
	st := scopeState(t)
	op := &core.Op{
		Kind: core.OpRequireV17Features, AgentID: "sender",
		RequiredFeatures: []string{core.FeatureMailboxRecovery},
	}
	var snapshot Snapshot
	before := Capture(st, op, &snapshot)
	_, events, err := st.Apply(op, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	emitted := 0
	var scratch []uint64
	err = projectChanges(Record{Serial: st.Serial}, before, st, op, events, &scratch,
		func(snapshotUnit) error { emitted++; return nil }, func(partyKey, partyKey) error { return nil })
	if err != nil || emitted != 0 || len(events) != 0 {
		t.Fatalf("reader marker appeared as an agent's action/history: units=%d events=%v err=%v", emitted, events, err)
	}
}

func TestMailboxScopesCoverActualQueuedSiblingChanges(t *testing.T) {
	for _, kind := range []string{core.OpRespond, core.OpQueueUpdate, core.OpWithdrawMessage} {
		t.Run(kind, func(t *testing.T) {
			st := scopeState(t)
			requests := make([]uint64, 0, 3)
			for n := 0; n < 3; n++ {
				res := scopeApply(t, st, &core.Op{Kind: core.OpSendMessage, Token: "sender-token", To: "a", MsgType: core.MsgRequest, Body: "sibling queue", QueueDebt: true})
				serial := res["msg_serial"].(uint64)
				requests = append(requests, serial)
				scopeApply(t, st, &core.Op{Kind: core.OpRespond, Token: "a-token", MsgSerial: serial, Disposition: "queue", QueueDebt: true})
			}
			op := &core.Op{Kind: kind, Token: "a-token", MsgSerial: requests[0], QueueDebt: true}
			switch kind {
			case core.OpRespond:
				op.Disposition = "approve"
			case core.OpQueueUpdate:
				op.QueueTail = true
			case core.OpWithdrawMessage:
				op.Token = "sender-token"
			}
			assertScopeCoverage(t, st, op, 23)
		})
	}
}

func TestAdoptionApprovalCapturesOutsideCoordinatorMailbox(t *testing.T) {
	st := scopeState(t)
	scopeApply(t, st, &core.Op{Kind: core.OpGrantRole, To: "b", Mode: core.RoleCoordinator})
	scopeApply(t, st, &core.Op{Kind: core.OpSweep, DeadAgents: []string{"a"}})
	res := scopeApply(t, st, &core.Op{Kind: core.OpSendMessage, Token: "sender-token", To: "b", MsgType: core.MsgRequest, Body: "old mailbox belongs to me", Adopt: "a"})
	op := &core.Op{Kind: core.OpRespond, Token: "b-token", MsgSerial: res["msg_serial"].(uint64), Disposition: "approve", AdoptAuthorised: true}
	assertScopeCoverage(t, st, op, len(st.Messages))
	for _, m := range st.Messages {
		if m.To == "a" {
			t.Fatal("setup: actual approval did not adopt the source mailbox")
		}
	}
}

func TestMergeApprovalCapturesOutsideHumanMailbox(t *testing.T) {
	st := scopeState(t)
	scopeApply(t, st, &core.Op{Kind: core.OpSweep, StaleAgents: []string{"a"}})
	res := scopeApply(t, st, &core.Op{
		Kind: core.OpSendMessage, Token: "sender-token", To: "b",
		MsgType: core.MsgRequest, Body: "repair", Merge: &core.MergeRequest{From: "a", Into: "sender"},
	})
	op := &core.Op{
		Kind: core.OpRespond, Token: "b-token", MsgSerial: res["msg_serial"].(uint64),
		Disposition: "approve", MergeActor: &core.MergeActor{ID: "b", Authority: "human"},
	}
	assertScopeCoverage(t, st, op, len(st.Messages))
	for _, m := range st.Messages {
		if m.To == "a" {
			t.Fatal("actual effect left source mail behind")
		}
	}
}

func TestRecoveryApprovalCapturesOutsideCoordinatorMailbox(t *testing.T) {
	st := scopeState(t)
	scopeApply(t, st, &core.Op{Kind: core.OpSweep, StaleAgents: []string{"a"}})
	res := scopeApply(t, st, &core.Op{
		Kind: core.OpSendMessage, Token: "sender-token", To: "b",
		MsgType: core.MsgRequest, Body: "recovery consent",
		Recovery: &core.RecoveryRequest{From: "a", Into: "sender"},
	})
	op := &core.Op{
		Kind: core.OpRespond, Token: "b-token", MsgSerial: res["msg_serial"].(uint64),
		Disposition: "approve", RecoveryActor: &core.MergeActor{ID: "b", Authority: "coordinator"},
	}
	assertScopeCoverage(t, st, op, len(st.Messages))
	for _, m := range st.Messages {
		if m.To == "a" {
			t.Fatal("actual recovery left source mail behind")
		}
	}
}
