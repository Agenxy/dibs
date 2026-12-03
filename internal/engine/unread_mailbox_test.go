// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

func TestUnreadMailboxBudgetFreesSpaceForDeliveryAndAcceptedWork(t *testing.T) {
	e, ctx, _ := capacityFixture(t, 2)
	send := func(body string) (uint64, error) {
		r, err := e.Do(ctx, &core.Op{
			Kind: core.OpSendMessage, Token: "sender-token", To: "reader", MsgType: core.MsgRequest, Body: body,
		})
		serial, _ := r["msg_serial"].(uint64)
		return serial, err
	}
	first, err := send("accepted work")
	if err != nil || first == 0 {
		t.Fatalf("setup accepted ask: %d / %v", first, err)
	}
	if _, err := e.Do(ctx, &core.Op{
		Kind: core.OpRespond, Token: "reader-token", MsgSerial: first, Disposition: "approve",
	}); err != nil {
		t.Fatalf("setup acceptance: %v", err)
	}
	second, err := send("read without accepting")
	if err != nil || second == 0 {
		t.Fatalf("setup delivered ask: %d / %v", second, err)
	}
	if _, err := e.GetMessage(ctx, "reader-token", second); err != nil {
		t.Fatalf("setup read receipt: %v", err)
	}

	for _, body := range []string{"first unread ask", "second unread ask"} {
		if serial, err := send(body); err != nil || serial == 0 {
			t.Fatalf("accepted or already-read mail blocked a new ask: %d / %v", serial, err)
		}
	}
	if _, err := send("third unread ask"); !errors.Is(err, core.ErrMailboxFull) {
		t.Fatalf("the actual unread bound did not hold: %v", err)
	}
	got, err := e.query(ctx, func() core.Result {
		c := e.state.MailboxCapacity("reader")
		return core.Result{
			"active": e.state.Messages[first].DurableDebt(), "read": e.state.Messages[second].DeliveredAt > 0,
			"depth": c.Depth, "accepted": c.AcceptedDebt,
		}
	})
	if err != nil || got["active"] != true || got["read"] != true || got["depth"] != 2 || got["accepted"] != 1 {
		t.Fatalf("unread and accepted budgets lost their separate counts: %v / %v", got, err)
	}
}

func TestAcceptedDebtWarningReachesWorkerAndCoordinatorWithoutBlockingMail(t *testing.T) {
	e, ctx, _ := capacityFixture(t, 2)
	coordinator := registerAgent(t, e, "coordinator")
	if _, err := e.GrantRole(ctx, "coordinator", core.RoleCoordinator); err != nil {
		t.Fatal("setup coordinator:", err)
	}
	if _, err := e.query(ctx, func() core.Result {
		e.state.Limits.MaxAcceptedDebt = 5
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	send := func() uint64 {
		t.Helper()
		r, err := e.Do(ctx, &core.Op{
			Kind: core.OpSendMessage, Token: "sender-token", To: "reader", MsgType: core.MsgRequest, Body: "work",
		})
		if err != nil {
			t.Fatalf("unread admission refused at accepted debt: %v", err)
		}
		return r["msg_serial"].(uint64)
	}
	pending := func(agent string) string {
		t.Helper()
		r, err := e.query(ctx, func() core.Result { return core.Result{"notices": e.pendingNotices(agent)} })
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(r["notices"])
	}
	var first uint64
	for i := range 5 {
		id := send()
		if i == 0 {
			first = id
		}
		if _, err := e.Do(ctx, &core.Op{
			Kind: core.OpRespond, Token: "reader-token", MsgSerial: id, Disposition: "approve",
		}); err != nil {
			t.Fatalf("acceptance %d: %v", i+1, err)
		}
		if i == 2 && strings.Contains(pending("reader"), "Stalled-work warning") {
			t.Fatal("warning fired below 80 percent")
		}
	}
	for _, receiver := range []string{"reader", "coordinator"} {
		if got := pending(receiver); strings.Count(got, "Stalled-work warning") != 1 || !strings.Contains(got, "4 of 5") {
			t.Fatalf("%s did not receive the single 80-percent warning: %s", receiver, got)
		}
	}
	if got := pending("sender"); strings.Contains(got, "Stalled-work warning") {
		t.Fatalf("accepted-debt warning went to an unrelated sender: %s", got)
	}
	id := send()
	_, err := e.Do(ctx, &core.Op{
		Kind: core.OpRespond, Token: "reader-token", MsgSerial: id, Disposition: "queue",
	})
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != "E_ACCEPTED_DEBT_FULL" {
		t.Fatalf("acceptance did not observe the separate ceiling: %v", err)
	}
	for _, tok := range []string{"reader-token", coordinator} {
		if _, err := e.Do(ctx, &core.Op{Kind: core.OpAckBoard, Token: tok, MailboxPage: true}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.Do(ctx, &core.Op{Kind: core.OpRespond, Token: "reader-token", MsgSerial: first, Disposition: "done"}); err != nil {
		t.Fatal("could not close an accepted request at capacity:", err)
	}
	if _, err := e.Do(ctx, &core.Op{Kind: core.OpRespond, Token: "reader-token", MsgSerial: id, Disposition: "queue"}); err != nil {
		t.Fatal("a completion did not free an accepted slot:", err)
	}
	if got := pending("reader"); strings.Contains(got, "Stalled-work warning") {
		t.Fatalf("the still-open warning episode repeated: %s", got)
	}
}
