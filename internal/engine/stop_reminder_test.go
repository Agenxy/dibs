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
// minutes was handed the same six open questions 92 times in two days. The
// question still comes back, at growing intervals, and it never stops.
func TestRepeatedStopRemindersBackOff(t *testing.T) {
	e, id := boardWithAgent(t)
	sender := registerAgent(t, e, "sender")
	askThroughEngine(t, e, sender, id, "the old question")
	if !strings.Contains(stopReason(t, e, id), "the old question") {
		t.Fatal("the arrival was not delivered: this test cannot see what it guards")
	}
	for i, wait := range []time.Duration{AnnounceRetry, time.Hour, 6 * time.Hour, 24 * time.Hour, 24 * time.Hour} {
		agePresentations(t, e, wait-time.Minute)
		if got := stopReason(t, e, id); got != "" {
			t.Fatalf("reminder %d came before %s had passed: %q", i+1, wait, got)
		}
		agePresentations(t, e, time.Minute)
		if got := stopReason(t, e, id); !strings.Contains(got, "the old question") {
			t.Fatalf("reminder %d never came after %s: %q", i+1, wait, got)
		}
	}
}

// A new message is not held back by an old one, and does not bring it along.
func TestNewMailIsNotHeldBackByAnOldReminder(t *testing.T) {
	e, id := boardWithAgent(t)
	sender := registerAgent(t, e, "sender")
	askThroughEngine(t, e, sender, id, "the old question")
	stopReason(t, e, id)
	agePresentations(t, e, AnnounceRetry)
	if got := stopReason(t, e, id); !strings.HasPrefix(got, stopReminderLead) {
		t.Fatalf("a repeat was announced as new mail: %q", got)
	}
	agePresentations(t, e, AnnounceRetry)
	askThroughEngine(t, e, sender, id, "the new question")
	got := stopReason(t, e, id)
	if !strings.HasPrefix(got, stopReasonLead) || !strings.Contains(got, "the new question") {
		t.Fatalf("new mail did not arrive at once: %q", got)
	}
	if strings.Contains(got, "the old question") {
		t.Fatalf("new mail brought the old question along early: %q", got)
	}
}

// Only a digest that reached the model lengthens the interval. A socket write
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
