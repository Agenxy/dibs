// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"fmt"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

func TestLargePassiveHookOnlyCreditsBoundedPresentation(t *testing.T) {
	board := newWakeRestartBoard(t)
	e, ctx, stop := board.start(t, nil)
	worker := contactReplayDo(t, e, ctx, &core.Op{
		Kind: core.OpRegister, Name: "worker", SessionID: "sess-worker",
	})["token"].(string)
	sender := registerAgent(t, e, "sender")
	body := strings.Repeat("private FYI ", 220)
	var first, last uint64
	for i := range core.MaxMailboxPage + 1 {
		last = contactReplayDo(t, e, ctx, &core.Op{
			Kind: core.OpSendMessage, Token: sender, To: "worker", MsgType: core.MsgNotify,
			Body: fmt.Sprintf("%d %s", i, body),
		})["msg_serial"].(uint64)
		if i == 0 {
			first = last
		}
	}
	poll := func() core.Result {
		t.Helper()
		r, err := e.HookPoll(ctx, "sess-worker", "UserPromptSubmit", "", false, false)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	shown := poll()
	if !resultFitsFYIPresentation(shown) || !strings.Contains(fmtResult(shown), fmt.Sprintf("#%d", first)) {
		t.Fatalf("first hook did not deliver a bounded view (size %d)", len(fmtResult(shown)))
	}
	if strings.Contains(fmtResult(shown), fmt.Sprintf("#%d", last)) {
		t.Fatal("setup: last FYI unexpectedly entered the first bounded view")
	}
	stop()
	e, ctx, _ = board.start(t, nil)
	later := poll()
	if !resultFitsFYIPresentation(later) || !strings.Contains(fmtResult(later), fmt.Sprintf("#%d", last)) ||
		strings.Contains(fmtResult(later), fmt.Sprintf("#%d", first)) {
		t.Fatalf("later hook lost omitted FYI or repeated shown FYI (size %d)", len(fmtResult(later)))
	}
	if r, err := e.ReadMail(ctx, worker, first, true); err != nil || !strings.Contains(fmtResult(r), body) {
		t.Fatalf("first FYI's full body was lost: %v", err)
	}
}

func TestLargeStopHookLeavesUnshownAnnouncementsEligible(t *testing.T) {
	e, agent := boardWithAgent(t)
	ctx := t.Context()
	worker, err := e.query(ctx, func() core.Result { return core.Result{"token": e.state.Agents[agent].Token} })
	if err != nil {
		t.Fatal(err)
	}
	sender := registerAgent(t, e, "sender")
	contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpAckBoard, Token: sender})
	contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpAckBoard, Token: worker["token"].(string)})
	space := strings.Repeat("large-space-", 4) + "fixture"
	contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpSpaceOpen, Token: sender, Space: space, Text: "fixture"})
	contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpSpaceJoin, Token: worker["token"].(string), Space: space})
	var first, next uint64
	for i := range 120 {
		if i%20 == 0 {
			if err := e.SetRateTokens(ctx, "sender", 60); err != nil {
				t.Fatal(err)
			}
		}
		serial := contactReplayDo(t, e, ctx, &core.Op{
			Kind: core.OpSpaceAnnounce, Token: sender, Space: space, Body: fmt.Sprintf("announcement %d", i),
		})["serial"].(uint64)
		switch i {
		case 0:
			first = serial
		case core.MaxMailboxPage:
			next = serial
		}
	}
	poll := func() core.Result {
		t.Helper()
		r, err := e.HookPoll(ctx, "sess-"+agent, "Stop", "", false, false)
		if err != nil {
			t.Fatal(err)
		}
		if r["decision"] != "block" || !resultFitsFYIPresentation(r) {
			t.Fatalf("Stop did not deliver bounded new mail (size %d)", len(fmtResult(r)))
		}
		return r
	}
	firstLine := fmt.Sprintf("Announcement #%d:", first)
	nextLine := fmt.Sprintf("Announcement #%d:", next)
	if got := fmtResult(poll()); !strings.Contains(got, firstLine) || strings.Contains(got, nextLine) {
		t.Fatalf("first Stop did not select exactly its own announcement references: %q", got)
	}
	if got := fmtResult(poll()); strings.Contains(got, firstLine) || !strings.Contains(got, nextLine) {
		t.Fatalf("later Stop repeated or lost an announcement reference: %q", got)
	}
}

func TestHeldSocketAnnouncementsFollowTheBoundedPrompt(t *testing.T) {
	e, reader := boardWithAgent(t)
	ctx := t.Context()
	identity, err := e.query(ctx, func() core.Result { return core.Result{"token": e.state.Agents[reader].Token} })
	if err != nil {
		t.Fatal(err)
	}
	worker := identity["token"].(string)
	sender := registerAgent(t, e, "sender")
	contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpAckBoard, Token: sender})
	contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpAckBoard, Token: worker})
	space := strings.Repeat("announcement-space-", 3)
	contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpSpaceOpen, Token: sender, Space: space, Text: "fixture"})
	contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpSpaceJoin, Token: worker, Space: space})
	var first, next uint64
	for i := range 120 {
		if i%20 == 0 {
			if err := e.SetRateTokens(ctx, "sender", 60); err != nil {
				t.Fatal(err)
			}
		}
		serial := contactReplayDo(t, e, ctx, &core.Op{
			Kind: core.OpSpaceAnnounce, Token: sender, Space: space, Body: fmt.Sprintf("announcement %d", i),
		})["serial"].(uint64)
		switch i {
		case 0:
			first = serial
		case core.MaxMailboxPage:
			next = serial
		}
	}
	session := "sess-" + reader
	offer, err := e.SocketOfferFor(ctx, worker, session, "", false)
	if err != nil || !strings.Contains(fmtResult(offer), fmt.Sprintf("#%d ", next)) {
		t.Fatalf("setup: socket batch did not include the later announcement: %v / %v", offer["offer"], err)
	}
	if _, err := e.SocketOfferFor(ctx, worker, session, offer["offer"].(string), true); err != nil {
		t.Fatal(err)
	}
	check := func(want uint64, excluded uint64) {
		t.Helper()
		got, err := e.HookPoll(ctx, session, "UserPromptSubmit", "", false, true)
		text := fmtResult(got)
		if err != nil || !resultFitsFYIPresentation(got) ||
			!strings.Contains(text, fmt.Sprintf("Announcement #%d:", want)) ||
			strings.Contains(text, fmt.Sprintf("Announcement #%d:", excluded)) {
			t.Fatalf("bounded prompt did not present the intended slice: %v / %v", got, err)
		}
	}
	check(first, next)
	check(next, first)
	// Drain the retained references. None of them represents an acknowledgement.
	for range 120/core.MaxMailboxPage + 1 {
		if _, err := e.HookPoll(ctx, session, "UserPromptSubmit", "", false, true); err != nil {
			t.Fatal(err)
		}
	}
	stop, err := e.HookPoll(ctx, session, "Stop", "", false, true)
	if err != nil || deliveredSomething(stop) {
		t.Fatalf("Stop repeated a referenced announcement: %v / %v", stop, err)
	}
	if _, err := e.query(ctx, func() core.Result {
		if got := len(e.state.Unacked(reader)); got != 120 {
			t.Errorf("presentation modified acknowledgement state: %d outstanding", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
