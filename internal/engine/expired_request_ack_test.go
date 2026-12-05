// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"slices"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestRecipientAckConsumesExpiredUnansweredRequest(t *testing.T) {
	e, ctx, cancel := runningEngine(t)
	t.Cleanup(cancel)
	do := func(op *core.Op) core.Result {
		t.Helper()
		got, err := e.Do(ctx, op)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	from := do(&core.Op{Kind: core.OpRegister, Name: "sender"})["token"].(string)
	to := do(&core.Op{Kind: core.OpRegister, Name: "recipient"})["token"].(string)
	do(&core.Op{Kind: core.OpAckBoard, Token: from})
	id := do(&core.Op{
		Kind: core.OpSendMessage, Token: from, To: "recipient", MsgType: core.MsgRequest,
		DeadlineSec: 60, Body: "request whose response clock has elapsed",
	})["msg_serial"].(uint64)
	if _, err := e.Inbox(ctx, to); err != nil {
		t.Fatal("start request response clock:", err)
	}
	if _, err := e.query(ctx, func() core.Result {
		deadline := e.state.Messages[id].Deadline
		_, err := e.applyAndLedger(&core.Op{Kind: core.OpSweep}, deadline.Add(time.Millisecond))
		return core.Result{"error": err}
	}); err != nil {
		t.Fatal("expire request:", err)
	}
	inbox := func() *core.Message {
		t.Helper()
		got, err := e.Inbox(ctx, to)
		if err != nil {
			t.Fatal(err)
		}
		mail := got["messages"].([]*core.Message)
		idx := slices.IndexFunc(mail, func(m *core.Message) bool { return m.Serial == id })
		if idx == -1 {
			return nil
		}
		return mail[idx]
	}
	if before := inbox(); before == nil || before.State != core.MsgStateExpiredSilent || before.Consumed {
		t.Fatalf("setup did not retain the unconsumed expired request: %+v", before)
	}
	ack := do(&core.Op{Kind: core.OpAckMessage, Token: to, MsgSerial: id})
	if ack["consumed"] != true || inbox() != nil {
		t.Fatalf("recipient ack left the expired request in inbox: %v", ack)
	}
}
