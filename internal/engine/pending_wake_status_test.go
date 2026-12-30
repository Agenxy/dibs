// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

func TestNewWakeCarriesPendingStatusWithoutRepeatingOldBodies(t *testing.T) {
	e, id := boardWithAgent(t)
	sender := registerAgent(t, e, "sender")
	ask := func(body string) uint64 {
		return contactReplayDo(t, e, t.Context(), &core.Op{
			Kind: core.OpSendMessage, Token: sender, To: id, MsgType: core.MsgQuestion, Body: body,
		})["msg_serial"].(uint64)
	}
	old := ask("original body")
	if got := stopReason(t, e, id); !strings.Contains(got, "original body") || strings.Contains(got, "Pending:") {
		t.Fatalf("one new item should wake without an extra status line: %q", got)
	}
	latest := ask("fresh body")
	got := stopReason(t, e, id)
	want := fmt.Sprintf("Pending: 1 unanswered question (#%d).", old)
	if !strings.Contains(got, "fresh body") || strings.Contains(got, "original body") || !strings.Contains(got, want) {
		t.Fatalf("expected only the new body and %q, got %q", want, got)
	}
	if got := stopReason(t, e, id); got != "" {
		t.Fatalf("pending status alone bought another turn: %q", got)
	}
	natural, err := e.HookPoll(t.Context(), "sess-"+id, "SessionStart", "", false, false)
	want = fmt.Sprintf("Pending: 2 unanswered questions (#%d, #%d).", old, latest)
	if err != nil || !strings.Contains(fmtResult(natural), want) || strings.Contains(fmtResult(natural), "fresh body") {
		t.Fatalf("SessionStart did not show pending status alone: %v / %v", natural, err)
	}
}

func TestSocketWakeCarriesPendingStatus(t *testing.T) {
	f := newDaemonEconomyFixture(t)
	ask := func(body string) uint64 {
		t.Helper()
		return f.do(t, &core.Op{
			Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgQuestion, Body: body,
		})["msg_serial"].(uint64)
	}
	old := ask("old socket body")
	if got := f.receive(t, time.Second); !strings.Contains(got, "old socket body") || strings.Contains(got, "Pending:") {
		t.Fatalf("one new socket item: %q", got)
	}
	f.hook(t, "UserPromptSubmit", false)
	f.hook(t, "Stop", true)
	ask("new socket body")
	want := fmt.Sprintf("Pending: 1 unanswered question (#%d).", old)
	if got := f.receive(t, time.Second); !strings.Contains(got, want) ||
		!strings.Contains(got, "new socket body") || strings.Contains(got, "old socket body") {
		t.Fatalf("socket wake want %q and only the new body: %q", want, got)
	}
}

func TestPendingStatusOmitsEveryItemInTheDigest(t *testing.T) {
	for _, route := range []string{"Stop", "SessionStart", "socket"} {
		t.Run(route, func(t *testing.T) {
			e, id := boardWithAgent(t)
			ctx := t.Context()
			row, err := e.query(ctx, func() core.Result { return core.Result{"token": e.state.Agents[id].Token} })
			if err != nil {
				t.Fatal(err)
			}
			recipient := row["token"].(string)
			sender := registerAgent(t, e, "sender")
			do := func(op *core.Op) core.Result { return contactReplayDo(t, e, ctx, op) }
			if _, err := e.HookPoll(ctx, "sess-"+id, "Stop", "", true, false); err != nil {
				t.Fatal(err)
			}
			do(&core.Op{Kind: core.OpSpaceOpen, Token: sender, Space: "digest-fixture", Text: "fixture"})
			do(&core.Op{Kind: core.OpSpaceJoin, Token: recipient, Space: "digest-fixture"})
			do(&core.Op{Kind: core.OpSpaceAnnounce, Token: sender, Space: "digest-fixture", Body: "announcement"})
			do(&core.Op{Kind: core.OpSendMessage, Token: sender, To: id, MsgType: core.MsgNotify, Body: "fresh FYI"})
			question := do(&core.Op{Kind: core.OpSendMessage, Token: recipient, To: "sender", MsgType: core.MsgQuestion, Body: "fixture question"})["msg_serial"].(uint64)
			do(&core.Op{Kind: core.OpRespond, Token: sender, MsgSerial: question, Disposition: "answer", Body: "fresh answer"})
			var output core.Result
			if route == "socket" {
				output, err = e.SocketOfferFor(ctx, recipient, "sess-"+id, "", false)
			} else {
				output, err = e.HookPoll(ctx, "sess-"+id, route, "", false, false)
			}
			got := fmtResult(output)
			if err != nil || !strings.Contains(got, "fresh FYI") || !strings.Contains(got, "digest-fixture") || !strings.Contains(got, "fresh answer") {
				t.Fatalf("setup: expected the complete mixed digest: %v / %v", output, err)
			}
			if strings.Contains(got, "Pending:") {
				t.Fatalf("digest repeated items in its own Pending line: %q", got)
			}
		})
	}
}

func TestPrivateAppWakePendingStatus(t *testing.T) {
	for _, mode := range []string{"idle", "active"} {
		t.Run(mode, func(t *testing.T) {
			app := testcodexipc.Start(t, mode, nil)
			e, ctx, worker, sender := nativeAppEngine(t)
			old := contactReplayDo(t, e, ctx, &core.Op{
				Kind: core.OpSendMessage, Token: sender, To: "worker", MsgType: core.MsgQuestion, Body: "old private body",
			})["msg_serial"].(uint64)
			awaitNative(t, app, 1)
			waitWakeDone(t, e, "worker")
			if _, err := e.ReadMail(ctx, worker, old, true); err != nil {
				t.Fatal(err)
			}
			newMail := nativeAppSend(t, e, ctx, sender)
			awaitNative(t, app, 2)
			p := app.Inputs()[1]["params"].(map[string]any)
			if mode == "idle" {
				p = p["turnStart"].(map[string]any)["request"].(map[string]any)
			}
			got := p["input"].([]any)[0].(map[string]any)["text"].(string)
			want := fmt.Sprintf("Dibs: new notify from sender.\nPending: 1 unread message (#%d), 1 unanswered question (#%d).", newMail, old)
			if got != want {
				t.Fatalf("private app notice = %q, want %q", got, want)
			}
		})
	}
}

func TestMixedPresentedMailboxStaysQuietAcrossRestart(t *testing.T) {
	board := newWakeRestartBoard(t)
	e, ctx, stop := board.start(t, nil)
	worker := contactReplayDo(t, e, ctx, &core.Op{
		Kind: core.OpRegister, Name: "worker", SessionID: "sess-worker",
	})["token"].(string)
	sender := registerAgent(t, e, "sender")
	send := func(from, to, kind, body string) uint64 {
		t.Helper()
		return contactReplayDo(t, e, ctx, &core.Op{
			Kind: core.OpSendMessage, Token: from, To: to, MsgType: kind, Body: body,
		})["msg_serial"].(uint64)
	}
	for _, token := range []string{worker, sender} {
		contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpAckBoard, Token: token})
	}
	contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpSpaceOpen, Token: sender, Space: "quiet-fixture", Text: "fixture"})
	contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpSpaceJoin, Token: worker, Space: "quiet-fixture"})
	a := contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpSpaceAnnounce, Token: sender, Space: "quiet-fixture", Body: "old announcement"})["serial"].(uint64)
	q := send(sender, "worker", core.MsgQuestion, "old incoming question")
	r := send(sender, "worker", core.MsgRequest, "old incoming request")
	outgoing := send(worker, "sender", core.MsgQuestion, "outgoing question")
	contactReplayDo(t, e, ctx, &core.Op{
		Kind: core.OpRespond, Token: sender, MsgSerial: outgoing, Disposition: "answer", Body: strings.Repeat("old verdict text ", 500),
	})
	first := stopReason(t, e, "worker")
	for _, want := range []string{"old incoming question", "old incoming request", "quiet-fixture", "continued in read_mail"} {
		if !strings.Contains(first, want) {
			t.Fatalf("setup: first Stop lacks %q: %q", want, first)
		}
	}
	stop()
	e, ctx, _ = board.start(t, nil)
	for range 50 {
		if got := stopReason(t, e, "worker"); got != "" {
			t.Fatalf("Stop after restart repeated mixed mailbox: %q", got)
		}
		if _, err := e.query(ctx, func() core.Result {
			delete(e.buckets, "worker") // admit all fixture calls at the normal tool entry point
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		tool := contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpHeartbeat, Token: worker})
		if tool["waiting"] != nil || strings.Contains(fmtResult(tool), "Pending:") {
			t.Fatalf("ordinary tool repeated mixed mailbox: %v", tool)
		}
	}
	send(sender, "worker", core.MsgQuestion, "only new body")
	got := stopReason(t, e, "worker")
	status := fmt.Sprintf("Pending: 1 unanswered question (#%d), 1 approval (#%d), 1 unacknowledged announcement (#%d), 1 update", q, r, a)
	if !strings.Contains(got, "only new body") || !strings.Contains(got, status) ||
		strings.Contains(got, "old incoming") || strings.Contains(got, "old verdict text") {
		t.Fatalf("new item should carry its own body and %q: %q", status, got)
	}
}

func TestAcceptedNativeFYICanStillReachTheModel(t *testing.T) {
	app := testcodexipc.Start(t, "idle", nil)
	e, ctx, worker, sender := nativeAppEngine(t)
	serial := nativeAppSend(t, e, ctx, sender)
	awaitNative(t, app, 1)
	waitWakeDone(t, e, "worker")
	tool := contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpHeartbeat, Token: worker})
	if tool["waiting"] == nil {
		t.Error("app input acceptance suppressed the first unseen-mail pointer")
	}
	res, err := e.HookPoll(ctx, testcodexipc.Thread, "Stop", "", false, false)
	if err != nil || !strings.Contains(fmtResult(res), "private body marker") {
		t.Fatalf("app input acceptance spent the unshown FYI #%d: %v / %v", serial, res, err)
	}
}
