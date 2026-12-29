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

func TestStopHoldsProgressForNaturalDeliveryWithoutRequiringReview(t *testing.T) {
	for _, event := range []string{"Stop", "SubagentStop"} {
		t.Run(event, func(t *testing.T) {
			e := New(core.NewState("milestone-stop", core.DefaultLimits()), &memLedger{}, deadProber{})
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			go e.Run(ctx)
			do := func(op *core.Op) core.Result {
				t.Helper()
				r, err := e.Do(ctx, op)
				if err != nil {
					t.Fatalf("setup %s: %v", op.Kind, err)
				}
				return r
			}
			lead := do(&core.Op{Kind: core.OpRegister, Name: "lead", Nonce: "lead-stop", SessionID: "lead-stop-session"})["token"].(string)
			worker := do(&core.Op{Kind: core.OpRegister, Name: "worker", Nonce: "worker-stop"})["token"].(string)
			do(&core.Op{Kind: core.OpAckBoard, Token: lead})
			parent := do(&core.Op{Kind: core.OpSendMessage, Token: lead, To: "worker", MsgType: core.MsgRequest, Body: "proof", Milestones: []string{"proof"}})["msg_serial"].(uint64)
			do(&core.Op{Kind: core.OpRespond, Token: worker, MsgSerial: parent, Disposition: "approve"})
			if _, err := e.GetMessage(ctx, lead, parent); err != nil {
				t.Fatal(err)
			}
			do(&core.Op{Kind: core.OpRespond, Token: worker, MsgSerial: parent, Disposition: "progress", Milestone: 1, Body: "ready"})
			if got, err := e.HookPoll(ctx, "lead-stop-session", "UserPromptSubmit", "", false, false); err != nil ||
				got["decision"] == "block" || strings.Contains(fmt.Sprint(got), "ready") ||
				!strings.Contains(fmt.Sprint(got), "reports progress") {
				t.Fatalf("prompt did not present the progress reference without its body: %v %v", got, err)
			}
			stop := func() core.Result {
				t.Helper()
				r, err := e.HookPoll(ctx, "lead-stop-session", event, "", false, false)
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			first := stop()
			if first["decision"] == "block" || deliveredSomething(first) {
				t.Fatalf("informational progress spent a Stop turn: %v", first)
			}
			if _, err := e.query(ctx, func() core.Result {
				if len(e.pendingNotices("lead")) == 0 || e.state.Messages[parent].OutcomeReadAt >= e.state.Messages[parent].Progress[0].Serial {
					t.Error("non-delivering Stop spent progress")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			natural, err := e.HookPoll(ctx, "lead-stop-session", "SessionStart", "", false, false)
			if err != nil || strings.Contains(fmtResult(natural), "reports progress") {
				t.Fatalf("SessionStart repeated already presented progress: %v %v", natural, err)
			}
			if second := stop(); second["decision"] == "block" {
				t.Fatalf("already presented progress blocked Stop: %v", second)
			}
			read, err := e.ReadMail(ctx, lead, parent, true)
			if err != nil || !strings.Contains(fmtResult(read), "ready") {
				t.Fatalf("the full progress was unavailable on read: %v / %v", read, err)
			}
		})
	}
}
