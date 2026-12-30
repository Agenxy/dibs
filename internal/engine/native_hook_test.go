// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/hookcustody"
)

func TestNativeHookSharesBudgetAndCreditsOnlyIncludedMailboxes(t *testing.T) {
	board := newWakeRestartBoard(t)
	e, ctx, stop := board.start(t, nil)
	const session, nonce = "native-hook-session", "replacement-cache-nonce"
	register := func(name, logical, recordNonce string) NativeHookCustody {
		t.Helper()
		r := contactReplayDo(t, e, ctx, &core.Op{
			Kind: core.OpRegister, Name: name, SessionID: logical,
			Nonce: recordNonce, Agent: &core.AgentInfo{HostID: e.HostID()},
		})
		return NativeHookCustody{Agent: r["agent_id"].(string), Token: r["token"].(string), Nonce: recordNonce}
	}
	first := register("hook-primary", session, "primary-cache-nonce")
	heir := register("hook-replacement", hookcustody.ReplacementSession(session, nonce), nonce)
	foreign := register("hook-foreign", "unrelated-logical-session", "foreign-cache-nonce")
	sender := registerAgent(t, e, "hook-sender")
	ids := map[string][]uint64{}
	for _, row := range []NativeHookCustody{first, heir, foreign} {
		for i := range 18 {
			if i%4 == 0 {
				if err := e.SetRateTokens(ctx, "hook-sender", 60); err != nil {
					t.Fatal(err)
				}
			}
			serial := contactReplayDo(t, e, ctx, &core.Op{
				Kind: core.OpSendMessage, Token: sender, To: row.Agent,
				MsgType: core.MsgNotify, Body: fmt.Sprintf("%s-%d %s", row.Agent, i, strings.Repeat("quoted \\\" ", 600)),
			})["msg_serial"].(uint64)
			ids[row.Agent] = append(ids[row.Agent], serial)
		}
	}
	poll := func() core.Result {
		t.Helper()
		plan, err := e.PrepareNativeHook(ctx, session, "UserPromptSubmit", e.HostID(), heir, "")
		if err != nil || plan == nil {
			t.Fatalf("prepare native hook: %v", err)
		}
		got, err := e.PresentNativeHook(ctx, plan)
		if err != nil || !resultFitsFYIPresentation(got) {
			t.Fatalf("shared native budget: %v", err)
		}
		return got
	}
	shown := fmtResult(poll())
	for _, row := range []NativeHookCustody{first, heir} {
		if !strings.Contains(shown, fmt.Sprintf("read_mail(%d)", ids[row.Agent][0])) || strings.Contains(shown, fmt.Sprintf("read_mail(%d)", ids[row.Agent][17])) {
			t.Fatal("combined native hook did not bound each selected mailbox before credit")
		}
	}
	if strings.Contains(shown, foreign.Agent) {
		t.Fatal("combined native hook enumerated another companion")
	}
	stop()
	e, ctx, _ = board.start(t, nil)
	later := fmtResult(poll())
	for _, row := range []NativeHookCustody{first, heir} {
		var omitted uint64
		for _, serial := range ids[row.Agent] {
			if !strings.Contains(shown, fmt.Sprintf("read_mail(%d)", serial)) {
				omitted = serial
				break
			}
		}
		if strings.Contains(later, fmt.Sprintf("read_mail(%d)", ids[row.Agent][0])) ||
			omitted == 0 || !strings.Contains(later, fmt.Sprintf("read_mail(%d)", omitted)) {
			t.Fatal("restart repeated a shown item or lost an omitted item")
		}
		got, err := e.ReadMail(ctx, row.Token, ids[row.Agent][0], true)
		if err != nil || !strings.Contains(fmtResult(got), "quoted") {
			t.Fatal("pointer presentation consumed the omitted notify body")
		}
	}
	// More than one bounded page can remain. Keep the all-items assertion,
	// but require progress and no repeated references at EVERY next hook,
	// rather than assuming the second hook can fit the last of eighteen.
	previous := shown + later
	for range 18 {
		missing := false
		for _, row := range []NativeHookCustody{first, heir} {
			for _, serial := range ids[row.Agent] {
				missing = missing || !strings.Contains(previous, fmt.Sprintf("read_mail(%d)", serial))
			}
		}
		if !missing {
			break
		}
		next := fmtResult(poll())
		progress := false
		for _, row := range []NativeHookCustody{first, heir} {
			for _, serial := range ids[row.Agent] {
				ref := fmt.Sprintf("read_mail(%d)", serial)
				if strings.Contains(next, ref) {
					if strings.Contains(previous, ref) {
						t.Fatal("bounded native hook repeated an earlier presentation")
					}
					progress = true
				}
			}
		}
		if !progress || strings.Contains(next, foreign.Agent) {
			t.Fatal("bounded native hook stopped progressing or exposed a foreign mailbox")
		}
		previous += next
	}
	for _, row := range []NativeHookCustody{first, heir} {
		if !strings.Contains(previous, fmt.Sprintf("read_mail(%d)", ids[row.Agent][17])) {
			t.Fatal("bounded native hooks never delivered the final omitted item")
		}
	}
	got, err := e.HookPollFrom(ctx, "unrelated-logical-session", "SessionStart", "", e.HostID(), false, true)
	if err != nil || !strings.Contains(fmtResult(got), fmt.Sprintf("#%d", ids[foreign.Agent][0])) {
		t.Fatal("another mailbox's hook presentation spent the foreign mailbox's freshness")
	}
}

func TestNativeHookChangedOrCancelledPlanCreditsNothing(t *testing.T) {
	e, id := boardWithAgent(t)
	ctx := t.Context()
	sender := registerAgent(t, e, "native-plan-sender")
	contactReplayDo(t, e, ctx, &core.Op{
		Kind: core.OpSendMessage, Token: sender, To: id,
		MsgType: core.MsgQuestion, Body: "native-plan-first",
	})
	prepare := func() *NativeHookPlan {
		t.Helper()
		plan, err := e.PrepareNativeHook(ctx, "sess-"+id, "Stop", e.HostID(), NativeHookCustody{}, "")
		if err != nil || plan == nil {
			t.Fatalf("prepare: %v", err)
		}
		return plan
	}
	plan := prepare()
	// A legacy hook can present a question using derived seen-once evidence
	// without advancing the ledger serial. Recheck presentation, not a serial.
	if _, err := e.HookPoll(ctx, "sess-"+id, "Stop", "", false, true); err != nil {
		t.Fatal(err)
	}
	if got, err := e.PresentNativeHook(ctx, plan); err != nil || len(got) != 0 {
		t.Fatal("stale plan was presented")
	}
	serial := contactReplayDo(t, e, ctx, &core.Op{
		Kind: core.OpSendMessage, Token: sender, To: id,
		MsgType: core.MsgQuestion, Body: "native-plan-unseen",
	})["msg_serial"].(uint64)
	plan = prepare()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	got, _ := e.PresentNativeHook(cancelled, plan)
	if len(got) != 0 {
		t.Fatal("cancelled hook returned a presentation")
	}
	got, err := e.PresentNativeHook(ctx, prepare())
	if err != nil || !strings.Contains(fmtResult(got), fmt.Sprintf("#%d", serial)) {
		t.Fatal("failed hook plan spent the next hook's item")
	}
}
