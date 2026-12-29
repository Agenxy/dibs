// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

// Enter through the authenticated bridge offer, write receipt and hook.
// A written FYI gets a passive reference while its full body stays readable.
func TestWrittenFYIIsReferencedAtPromptWithoutConsumingBody(t *testing.T) {
	e := New(core.NewState("fyi-socket", core.DefaultLimits()), &memLedger{}, deadProber{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go e.Run(ctx)
	do := func(op *core.Op) core.Result {
		t.Helper()
		res, err := e.Do(ctx, op)
		if err != nil {
			t.Fatalf("setup %s: %v", op.Kind, err)
		}
		return res
	}
	tokens := map[string]string{}
	for _, id := range []string{"reader", "sender"} {
		tokens[id] = do(&core.Op{Kind: core.OpRegister, Name: id, SessionID: id + "-session", Nonce: "fyi-socket-" + id})["token"].(string)
		do(&core.Op{Kind: core.OpAckBoard, Token: tokens[id]})
	}
	if _, err := e.HookPoll(ctx, "reader-session", "Stop", "", true, false); err != nil {
		t.Fatal(err)
	}
	id := do(&core.Op{Kind: core.OpSendMessage, Token: tokens["sender"], To: "reader", MsgType: core.MsgNotify, Body: "confirmed-full-fyi"})["msg_serial"].(uint64)
	offer, err := e.SocketOfferFor(ctx, tokens["reader"], "reader-session", "", false)
	if err != nil || !strings.Contains(fmt.Sprint(offer["digest"]), "confirmed-full-fyi") {
		t.Fatalf("setup offer missing body: %v %v", offer, err)
	}
	consumed := func() bool {
		t.Helper()
		res, err := e.query(ctx, func() core.Result { return core.Result{"consumed": e.state.Messages[id].Consumed} })
		if err != nil {
			t.Fatal(err)
		}
		return res["consumed"].(bool)
	}
	if consumed() {
		t.Fatal("building an unwritten offer consumed FYI")
	}
	// The writer can report settlement after the session's most recent
	// activity. That timestamp still says nothing about the pending frame.
	do(&core.Op{Kind: core.OpHeartbeat, Token: tokens["reader"]})
	if _, err := e.SocketOfferFor(ctx, tokens["reader"], "reader-session", offer["offer"].(string), true); err != nil {
		t.Fatal(err)
	}
	if consumed() {
		t.Fatal("unconfirmed socket write consumed FYI")
	}
	do(&core.Op{Kind: core.OpHeartbeat, Token: tokens["reader"]})
	if consumed() {
		t.Fatal("an authenticated heartbeat consumed the socket FYI")
	}
	prompt, err := e.HookPoll(ctx, "reader-session", "UserPromptSubmit", "", false, false)
	if err != nil || !strings.Contains(fmtResult(prompt), fmt.Sprintf("read_mail(%d)", id)) ||
		strings.Contains(fmtResult(prompt), "confirmed-full-fyi") || consumed() {
		t.Fatalf("written FYI must be referenced without consuming or repeating its body: %v %v", prompt, err)
	}
	again, err := e.HookPoll(ctx, "reader-session", "Stop", "", false, false)
	if err != nil || deliveredSomething(again) {
		t.Fatalf("Stop repeated the referenced FYI: %v %v", again, err)
	}
	read, err := e.ReadMail(ctx, tokens["reader"], id, true)
	if err != nil || !strings.Contains(fmtResult(read), "confirmed-full-fyi") || !consumed() {
		t.Fatalf("explicit full read lost the FYI or failed to consume it: %v %v", read, err)
	}
}

func TestHeldSocketFYIOmittedByPromptStaysUnseen(t *testing.T) {
	e, reader := boardWithAgent(t)
	ctx := t.Context()
	token, err := e.query(ctx, func() core.Result { return core.Result{"token": e.state.Agents[reader].Token} })
	if err != nil {
		t.Fatal(err)
	}
	receiver := token["token"].(string)
	sender := registerAgent(t, e, "sender")
	session := "sess-" + reader
	old := contactReplayDo(t, e, ctx, &core.Op{
		Kind: core.OpSendMessage, Token: sender, To: reader, MsgType: core.MsgNotify,
		Body: "older held FYI",
	})["msg_serial"].(uint64)
	offer, err := e.SocketOfferFor(ctx, receiver, session, "", false)
	if err != nil || !strings.Contains(fmtResult(offer), "older held FYI") {
		t.Fatalf("setup: socket did not offer the older FYI: %v / %v", offer, err)
	}
	if _, err := e.SocketOfferFor(ctx, receiver, session, offer["offer"].(string), true); err != nil {
		t.Fatal(err)
	}
	for range core.MaxMailboxPage {
		contactReplayDo(t, e, ctx, &core.Op{
			Kind: core.OpSendMessage, Token: sender, To: reader, MsgType: core.MsgRequest,
			RequestPriority: "high", Body: "later priority mail",
		})
	}
	first, err := e.HookPoll(ctx, session, "UserPromptSubmit", "", false, true)
	pointer := fmt.Sprintf("read_mail(%d)", old)
	if err != nil || !deliveredSomething(first) || strings.Contains(fmtResult(first), pointer) {
		t.Fatalf("setup: first prompt did not omit the held FYI from its bounded page: %v / %v", first, err)
	}
	if _, err := e.query(ctx, func() core.Result {
		m := e.state.Messages[old]
		if m.Consumed || e.messagePresented(reader, m) {
			t.Error("the first prompt credited an omitted FYI")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	second, err := e.HookPoll(ctx, session, "UserPromptSubmit", "", false, true)
	if err != nil || !strings.Contains(fmtResult(second), pointer) || strings.Contains(fmtResult(second), "older held FYI") {
		t.Fatalf("the next prompt lost the deferred reference: %v / %v", second, err)
	}
	stop, err := e.HookPoll(ctx, session, "Stop", "", false, true)
	if err != nil || deliveredSomething(stop) {
		t.Fatalf("Stop repeated an item listed by a prompt: %v / %v", stop, err)
	}
}
