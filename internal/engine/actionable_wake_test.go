// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

func TestActionableWakeThroughStop(t *testing.T) {
	e := New(core.NewState("actionable-wake", core.DefaultLimits()), &memLedger{}, deadProber{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go e.Run(ctx)
	do := func(op *core.Op) core.Result {
		t.Helper()
		r, err := e.Do(ctx, op)
		if err != nil || r["error"] != nil {
			t.Fatalf("%s: %v %v", op.Kind, r, err)
		}
		return r
	}
	asker := do(&core.Op{Kind: core.OpRegister, Name: "asker", SessionID: "actionable-stop"})["token"].(string)
	worker := do(&core.Op{Kind: core.OpRegister, Name: "worker"})["token"].(string)
	do(&core.Op{Kind: core.OpAckBoard, Token: asker})
	stop := func(wantWake bool, bodies ...string) {
		t.Helper()
		r, err := e.HookPoll(ctx, "actionable-stop", "Stop", "", false, false)
		if err != nil || (r["decision"] == "block") != wantWake {
			t.Errorf("Stop wake wanted %v: %v %v", wantWake, r, err)
		}
		for _, body := range bodies {
			if !strings.Contains(fmtResult(r), body) {
				t.Errorf("Stop digest missing %q: %v", body, r)
			}
		}
	}
	parent := do(&core.Op{
		Kind: core.OpSendMessage, Token: asker, To: "worker", MsgType: core.MsgRequest,
		Body: "build", Milestones: []string{"first step"},
	})["msg_serial"].(uint64)
	do(&core.Op{Kind: core.OpRespond, Token: worker, MsgSerial: parent, Disposition: "approve"})
	stop(false)
	do(&core.Op{Kind: core.OpRespond, Token: worker, MsgSerial: parent, Disposition: "progress", Milestone: 1, Body: "first step complete"})
	stop(false)
	do(&core.Op{Kind: core.OpRespond, Token: worker, MsgSerial: parent, Disposition: "done", Body: "build complete"})
	stop(true, "build complete", "first step complete")
	do(&core.Op{
		Kind: core.OpSendMessage, Token: worker, To: "asker", MsgType: core.MsgNotify,
		RequestPriority: "low", Body: "low FYI",
	})
	stop(false)
	do(&core.Op{Kind: core.OpSendMessage, Token: worker, To: "asker", MsgType: core.MsgNotify, Body: "normal mail"})
	stop(true, "normal mail", "low FYI")
	do(&core.Op{Kind: core.OpSendMessage, Token: asker, To: "worker", MsgType: core.MsgQuestion, Body: "will you answer?"})
	do(&core.Op{Kind: core.OpSignOff, Token: worker})
	stop(true, "expired", "finished deliberately")
	stop(false)
}

func TestLowNotifyRidesTheNextActualSocketWake(t *testing.T) {
	f := newDaemonEconomyFixture(t)
	f.do(t, &core.Op{Kind: core.OpAckBoard, Token: f.token})
	f.do(t, &core.Op{
		Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgNotify,
		RequestPriority: "low", Body: "low FYI",
	})
	select {
	case text := <-f.wire:
		t.Fatalf("low notify alone bought a socket write: %q", text)
	case <-time.After(2 * wakeBurstWindow):
	}
	f.do(t, &core.Op{Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgRequest, Body: "new work"})
	if text := f.receive(t, time.Second); !strings.Contains(text, "new work") || !strings.Contains(text, "low FYI") {
		t.Fatalf("socket wake did not carry work and FYI: %q", text)
	}
}

func TestLowNotifyDoesNotEnterTheNativeAppRoute(t *testing.T) {
	ipc := testcodexipc.Start(t, "active", nil)
	e, ctx, _, sender := nativeAppEngine(t)
	send := func(kind, priority string) {
		t.Helper()
		r, err := e.Do(ctx, &core.Op{
			Kind: core.OpSendMessage, Token: sender, To: "worker", MsgType: kind,
			RequestPriority: priority, Body: "mail for the worker",
		})
		if err != nil || r["msg_serial"] == nil {
			t.Fatalf("setup send: %v / %v", r, err)
		}
	}
	send(core.MsgNotify, "low")
	waitWakeDone(t, e, "worker")
	if got := ipc.Inputs(); len(got) != 0 {
		t.Fatalf("low notify alone entered the native app: %v", got)
	}
	send(core.MsgQuestion, "")
	awaitNative(t, ipc, 1)
	waitWakeDone(t, e, "worker")
	if got := ipc.Inputs(); len(got) != 1 || !strings.Contains(fmtResult(got[0]), "Dibs: new question from sender.") {
		t.Fatalf("native input for new question: %v", got)
	}
}
