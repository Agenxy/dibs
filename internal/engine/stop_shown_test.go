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
