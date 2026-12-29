// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"fmt"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

// A natural prompt can present a reference once. The question still needs
// an answer, but Stop has no reason to interrupt that turn again.
func TestQuestionShownAtUserPromptSubmitStaysQuietAtStop(t *testing.T) {
	e, ctx, cancel := runningEngine(t)
	defer cancel()

	register := func(name, nonce, session string) string {
		t.Helper()
		res, err := e.Do(ctx, &core.Op{
			Kind: core.OpRegister, Name: name, AgentKind: core.KindPersistent,
			Nonce: nonce, SessionID: session, NewToken: "tok-" + name,
		})
		if err != nil {
			t.Fatalf("register %s: %v", name, err)
		}
		tok, _ := res["token"].(string)
		return tok
	}
	sender := register("sender", "sender-nonce", "sender-session")
	worker := register("worker", "worker-nonce", "worker-session")

	sent, err := e.Do(ctx, &core.Op{
		Kind: core.OpSendMessage, Token: sender, To: "worker",
		MsgType: core.MsgQuestion, Body: "what happened?",
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	serial := sent["msg_serial"].(uint64)

	// The natural prompt carries the envelope reference without quoting its body.
	typed, err := e.HookPoll(ctx, "worker-session", "UserPromptSubmit", "", false, false)
	if err != nil {
		t.Fatalf("UserPromptSubmit: %v", err)
	}
	if typed["decision"] == "block" || !strings.Contains(fmt.Sprint(typed), fmt.Sprintf("read_mail(%d)", serial)) ||
		strings.Contains(fmt.Sprint(typed), "what happened?") {
		t.Fatalf("natural prompt did not present just the question reference: %v", typed)
	}

	stopped, err := e.HookPoll(ctx, "worker-session", "Stop", "", false, false)
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if stopped["decision"] == "block" || deliveredSomething(stopped) {
		t.Fatalf("Stop repeated a question already shown at the prompt: %v", stopped)
	}
	inbox, err := e.InboxPage(ctx, worker, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	items := inbox["inbox"].([]core.Result)
	if len(items) != 1 || items[0]["serial"] != serial || items[0]["state"] != core.MsgStateDelivered ||
		items[0]["body"] != "what happened?" {
		t.Fatalf("the unanswered question was not available in the inbox: %v", items)
	}
}

// A natural prompt from a session the board cannot resolve must leave
// the question eligible to reach the recipient on its next Stop.
func TestAPollThatDeliversNothingSpendsNothing(t *testing.T) {
	e, ctx, cancel := runningEngine(t)
	defer cancel()

	res, err := e.Do(ctx, &core.Op{
		Kind: core.OpRegister, Name: "sender", AgentKind: core.KindPersistent,
		Nonce: "s-nonce", SessionID: "s-session", NewToken: "tok-sender",
	})
	if err != nil {
		t.Fatal(err)
	}
	sender, _ := res["token"].(string)
	if _, err := e.Do(ctx, &core.Op{
		Kind: core.OpRegister, Name: "victim", AgentKind: core.KindPersistent,
		Nonce: "v-nonce", SessionID: "victim-session", NewToken: "tok-victim",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Do(ctx, &core.Op{
		Kind: core.OpSendMessage, Token: sender, To: "victim",
		MsgType: core.MsgQuestion, Body: "for the victim only",
	}); err != nil {
		t.Fatal(err)
	}

	unresolved, err := e.HookPoll(ctx, "unregistered-session", "UserPromptSubmit", "", false, false)
	if err != nil || deliveredSomething(unresolved) || strings.Contains(fmt.Sprint(unresolved), "for the victim only") {
		t.Fatalf("an unresolved prompt presented a mailbox: %v / %v", unresolved, err)
	}

	// The victim's own turn-end must still wake it.
	stopped, err := e.HookPoll(ctx, "victim-session", "Stop", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	if stopped["decision"] != "block" || !deliveredSomething(stopped) {
		t.Error("a poll by somebody else consumed the victim's wake: its mail is " +
			"delivered to nobody and the board reports success to everyone")
	}
}
