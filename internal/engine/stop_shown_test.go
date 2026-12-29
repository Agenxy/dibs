// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func stopReason(t *testing.T, e *Engine, id string) string {
	t.Helper()
	out, err := e.HookPoll(context.Background(), "sess-"+id, "Stop", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	if out["decision"] != "block" {
		return ""
	}
	return fmt.Sprint(out["reason"])
}

func askThroughEngine(t *testing.T, e *Engine, sender, id, body string) {
	t.Helper()
	if _, err := e.Do(context.Background(), &core.Op{
		Kind: core.OpSendMessage, Token: sender, To: id, MsgType: core.MsgQuestion, Body: body,
	}); err != nil {
		t.Fatal(err)
	}
}

// Age the recorded presentation, on the writer, instead of waiting for it.
func agePresentations(t *testing.T, e *Engine, by time.Duration) {
	t.Helper()
	if _, err := e.query(context.Background(), func() core.Result {
		for key, at := range e.wokeFor {
			e.wokeFor[key] = at.Add(-by)
		}
		return core.Result{}
	}); err != nil {
		t.Fatal(err)
	}
}

// Every blocking Stop buys a model turn. An agent that ends a turn every few
// minutes was handed the same six open questions 92 times. Once is enough: an
// agent that saw a question decides for itself when to answer it.
func TestAQuestionSeenAtStopNeverComesBack(t *testing.T) {
	e, id := boardWithAgent(t)
	sender := registerAgent(t, e, "sender")
	askThroughEngine(t, e, sender, id, "the old question")
	if !strings.Contains(stopReason(t, e, id), "the old question") {
		t.Fatal("the arrival was not delivered: this test cannot see what it guards")
	}
	for _, wait := range []time.Duration{AnnounceRetry, time.Hour, 48 * time.Hour} {
		agePresentations(t, e, wait)
		if got := stopReason(t, e, id); got != "" {
			t.Fatalf("a question the agent had seen came back after %s: %q", wait, got)
		}
	}
	// Quiet is not lost: the agent can still ask for it.
	if mail := e.state.Inbox(id); len(mail) != 1 {
		t.Fatalf("the question left the inbox unanswered: %v", mail)
	}
	askThroughEngine(t, e, sender, id, "the new question")
	got := stopReason(t, e, id)
	if !strings.Contains(got, "the new question") || strings.Contains(got, "the old question") {
		t.Fatalf("new mail must arrive at once and alone: %q", got)
	}
}

// Only a digest that reached the model settles a question. A socket write
// carries no such proof, so an agent that never saw the mail keeps its retry.
func TestAnUnseenWakeKeepsItsShortRetry(t *testing.T) {
	e, id := boardWithAgent(t)
	sender := registerAgent(t, e, "sender")
	askThroughEngine(t, e, sender, id, "never seen")
	at := time.Now()
	for range 4 {
		if _, err := e.query(context.Background(), func() core.Result {
			keys := e.wakeKeys(id, at)
			if len(keys) != 1 {
				t.Errorf("an unseen question was not due again: %v", keys)
			}
			e.markWoken(keys, at)
			return core.Result{}
		}); err != nil {
			t.Fatal(err)
		}
		at = at.Add(AnnounceRetry)
	}
}

// Each authenticated inbox surface and a real blocking Stop can present the
// question. A daemon restart must preserve that observation without answering it.
func TestPresentedQuestionStaysQuietAfterRestart(t *testing.T) {
	for _, surface := range []string{"Stop", "inbox", "check_in", "read_mail"} {
		t.Run(surface, func(t *testing.T) {
			board := newWakeRestartBoard(t)
			e, ctx, stop := board.start(t, nil)
			worker := contactReplayDo(t, e, ctx, &core.Op{
				Kind: core.OpRegister, Name: "worker", SessionID: "sess-worker",
			})["token"].(string)
			sender := registerAgent(t, e, "sender")
			serial := contactReplayDo(t, e, ctx, &core.Op{
				Kind: core.OpSendMessage, Token: sender, To: "worker", MsgType: core.MsgQuestion, Body: "already shown",
			})["msg_serial"].(uint64)
			var got core.Result
			var err error
			switch surface {
			case "Stop":
				if !strings.Contains(stopReason(t, e, "worker"), "already shown") {
					t.Fatal("setup: question was not shown at Stop")
				}
			case "inbox":
				got, err = e.InboxPage(ctx, worker, "", 0)
			case "check_in":
				got, err = e.Do(ctx, &core.Op{Kind: core.OpAckBoard, Token: worker, MailboxPage: true})
			case "read_mail":
				got, err = e.ReadMail(ctx, worker, serial, true)
			}
			if surface != "Stop" && (err != nil || !strings.Contains(fmtResult(got), "already shown")) {
				t.Fatalf("setup: %s did not show the question: %v", surface, err)
			}
			stop()

			e, ctx, _ = board.start(t, nil)
			if got := stopReason(t, e, "worker"); got != "" {
				t.Fatalf("restart repeated a question already seen through %s: %q", surface, got)
			}
			mail, err := e.InboxPage(ctx, worker, "", 0)
			if err != nil || !strings.Contains(fmtResult(mail), "already shown") {
				t.Fatal("seen question was removed from the requested inbox")
			}
			askThroughEngine(t, e, sender, "worker", "new question")
			if got := stopReason(t, e, "worker"); !strings.Contains(got, "new question") || strings.Contains(got, "already shown") {
				t.Fatalf("expected just the new body after restart: %q", got)
			}
		})
	}
}

func TestUserPromptOnlyShowsNewMailboxItems(t *testing.T) {
	e, id := boardWithAgent(t)
	sender := registerAgent(t, e, "sender")
	askThroughEngine(t, e, sender, id, "seen before user prompt")
	if !strings.Contains(stopReason(t, e, id), "seen before user prompt") {
		t.Fatal("setup: Stop did not show the first question")
	}
	prompt := func() core.Result {
		t.Helper()
		res, err := e.HookPoll(t.Context(), "sess-"+id, "UserPromptSubmit", "", false, false)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	for range 50 {
		if got := prompt(); deliveredSomething(got) {
			t.Fatalf("UserPromptSubmit repeated a seen item: %v", got)
		}
	}
	fresh := contactReplayDo(t, e, t.Context(), &core.Op{
		Kind: core.OpSendMessage, Token: sender, To: id, MsgType: core.MsgQuestion, Body: "new at user prompt",
	})["msg_serial"].(uint64)
	if got := fmtResult(prompt()); !strings.Contains(got, fmt.Sprintf("#%d", fresh)) ||
		strings.Contains(got, "seen before user prompt") {
		t.Fatalf("UserPromptSubmit did not show just the new item: %s", got)
	}
	if got := prompt(); deliveredSomething(got) {
		t.Fatalf("UserPromptSubmit showed its own presentation twice: %v", got)
	}
}

func TestNewMailDigestUsesNeutralText(t *testing.T) {
	e, id := boardWithAgent(t)
	sender := registerAgent(t, e, "sender")
	askThroughEngine(t, e, sender, id, "test question")
	_, err := e.query(t.Context(), func() core.Result {
		for _, m := range e.state.Inbox(id) {
			m.SentAt = time.Now().Add(-2 * time.Hour)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got := stopReason(t, e, id)
	if !strings.Contains(got, "test question") {
		t.Fatalf("setup: question did not arrive: %q", got)
	}
	if strings.Contains(got, "the sender is waiting") || strings.Contains(got, "waiting 2h") {
		t.Fatalf("new mail included pressure or age: %q", got)
	}
}
