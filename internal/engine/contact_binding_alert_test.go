// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

func TestUnwakeableBindingAlertsOnceAcrossReadAndRestart(t *testing.T) {
	t.Setenv("DIBS_DIR", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("DIBS_TEST_FORBID_APP_OPEN", "1")
	led := &memLedger{}
	e, ctx := runContactReplayEngine(t, core.NewState("contact-restart", core.DefaultLimits()), led, nil)
	lead := contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpRegister, Name: "lead", Nonce: "fixture-lead"})["token"].(string)
	contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpGrantRole, To: "lead", Mode: core.RoleCoordinator})
	sender := contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpRegister, Name: "sender", Nonce: "fixture-sender"})["token"].(string)
	recipient := contactReplayDo(t, e, ctx, &core.Op{
		Kind: core.OpRegister, Name: "worker", Nonce: "fixture-worker", AgentKind: core.KindPersistent,
		SessionID: "019ffe52-0eaf-7f60-81cc-6ab1298d76ec",
		Agent:     &core.AgentInfo{Harness: "Codex", Surface: harnessenv.ChatGPTCloudExec},
	})["token"].(string)

	first := sendToCloudContactFixture(t, e, ctx, sender)
	alert := assertCloudContactAlerts(t, e, ctx, lead, first, true)
	if alert == 0 {
		t.Fatal("setup: first send must create a contact")
	}
	assertContactBindingReaderFence(t, e, ctx, led)
	if err := e.ReportHumanDelivery(ctx, alert, "relay-fixture", "posted", ""); err != nil {
		t.Fatal("setup: record first alert delivery:", err)
	}
	joined := sendToCloudContactFixture(t, e, ctx, sender)
	assertCloudContactAlerts(t, e, ctx, lead, joined, false)
	assertSenderContactReceipt(t, e, ctx, sender, joined, alert)
	readCloudContactFixture(t, e, ctx, recipient, alert)

	second := sendToCloudContactFixture(t, e, ctx, sender)
	assertCloudContactAlerts(t, e, ctx, lead, second, false)
	readCloudContactFixture(t, e, ctx, recipient, 0)

	restarted, restartCtx := replayContactEngine(t, e, ctx, led)
	third := sendToCloudContactFixture(t, restarted, restartCtx, sender)
	assertCloudContactAlerts(t, restarted, restartCtx, lead, third, false)
	readCloudContactFixture(t, restarted, restartCtx, recipient, 0)

	contactReplayDo(t, restarted, restartCtx, &core.Op{
		Kind: core.OpBindSession, Token: recipient, SessionID: "019ffe52-0eaf-7f60-81cc-6ab1298d76ed",
	})
	fourth := sendToCloudContactFixture(t, restarted, restartCtx, sender)
	assertCloudContactAlerts(t, restarted, restartCtx, lead, fourth, true)
	checkChangedContactReason(t, restarted, restartCtx, lead, sender, recipient)
}

func assertSenderContactReceipt(t *testing.T, e *Engine, ctx context.Context, sender string, mail, contact uint64) {
	t.Helper()
	read, err := e.ReadMail(ctx, sender, mail, true)
	receipt, _ := read["contact_receipt"].(core.Result)
	if err != nil || receipt["contact_serial"] != contact || receipt["state"] != "posted" {
		t.Fatalf("sender's own mail did not have its single posting receipt: %v (%v)", receipt, err)
	}
}

func assertContactBindingReaderFence(t *testing.T, e *Engine, ctx context.Context, led *memLedger) {
	t.Helper()
	r, err := e.query(ctx, func() core.Result {
		for _, op := range led.ops {
			if op.ContactBinding != nil {
				break
			}
			if op.Kind == core.OpRequireV24Features &&
				slices.Contains(op.RequiredFeatures, core.FeatureContactBindingNotices) {
				return core.Result{"fenced": true}
			}
		}
		return nil
	})
	if err != nil || r["fenced"] != true {
		t.Fatalf("binding-aware contact was written without its older-reader fence: %v (%v)", r, err)
	}
}

func checkChangedContactReason(t *testing.T, e *Engine, ctx context.Context, lead, sender, recipient string) {
	t.Helper()
	var mail uint64
	_, err := e.query(ctx, func() core.Result {
		now := time.Now()
		r, err := e.applyAndLedger(&core.Op{
			Kind: core.OpSendMessage, Token: sender, To: "worker", MsgType: core.MsgRequest, Body: "diagnosed fixture",
		}, now)
		if err != nil {
			return core.Result{"error": err}
		}
		mail = r["msg_serial"].(uint64)
		e.escalateNativeTurnMail(e.state.Agents["worker"], core.ContactTurnsEnded, now)
		return nil
	})
	if err != nil || mail == 0 {
		t.Fatalf("could not record a new diagnosed source: %v", err)
	}
	alert := assertCloudContactAlerts(t, e, ctx, lead, mail, true)
	readCloudContactFixture(t, e, ctx, recipient, alert)

	// A different diagnosis opens its own alert without re-arming the
	// original cause on the same binding.
	later := sendToCloudContactFixture(t, e, ctx, sender)
	assertCloudContactAlerts(t, e, ctx, lead, later, false)

	_, err = e.query(ctx, func() core.Result {
		e.escalateNativeTurnMail(e.state.Agents["worker"], core.ContactContextFull, time.Now())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	assertCloudContactAlerts(t, e, ctx, lead, later, true)
	next := sendToCloudContactFixture(t, e, ctx, sender)
	r, err := e.query(ctx, func() core.Result {
		worker := e.state.Agents["worker"]
		watch := nativeTurnWatch{reason: core.ContactTurnsEnded}
		e.finishHeldTurnContact(worker, &watch, watch.reason, time.Now())
		e.joinNativeEpisode(worker, watch, time.Now())
		return core.Result{
			"contact": watch.contact, "source": e.state.Messages[next].ContactEscalatedAt,
		}
	})
	if err != nil || r["contact"] != uint64(0) || r["source"] != uint64(0) {
		t.Fatalf("a quiet diagnosis joined the different open alert: %v (%v)", r, err)
	}
}

func sendToCloudContactFixture(t *testing.T, e *Engine, ctx context.Context, sender string) uint64 {
	t.Helper()
	contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpSweep, StaleAgents: []string{"worker"}})
	r := contactReplayDo(t, e, ctx, &core.Op{
		Kind: core.OpSendMessage, Token: sender, To: "worker", MsgType: core.MsgRequest, Body: "private fixture request",
	})
	if !strings.Contains(fmt.Sprint(r["unwakeable"]), "cannot wake") {
		t.Fatalf("sender lost the wake warning: %v", r)
	}
	serial := r["msg_serial"].(uint64)

	// Observe completion of the real finite arrival batch before asserting
	// absence. Returning from send only proves the mail was stored.
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		state, err := e.query(wait, func() core.Result {
			return core.Result{
				"batched": e.wakeBursts["worker"] != nil,
				"unread":  unreadContactAsk(e.state.Messages[serial]),
			}
		})
		if err != nil || state["unread"] != true {
			t.Fatalf("mail %d went missing or was read by the alert path: %v (%v)", serial, state, err)
		}
		if state["batched"] == false {
			return serial
		}
		select {
		case <-tick.C:
		case <-wait.Done():
			t.Fatal("send's wake decision did not finish:", wait.Err())
		}
	}
}

func assertCloudContactAlerts(t *testing.T, e *Engine, ctx context.Context, lead string, mail uint64, want bool) uint64 {
	t.Helper()
	pending, err := e.PendingForHuman(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var alert uint64
	for _, n := range pending {
		if n.Type == "contact" && n.Contact != nil && n.Contact.Message == mail {
			alert = n.Serial
		}
	}
	if (alert != 0) != want {
		t.Errorf("mail %d: has a fresh alert for the person=%v, want %v", mail, alert != 0, want)
	}
	news := readContactUpdates(t, e, ctx, lead, "inbox")
	if strings.Contains(news, "contact alert") != want {
		t.Errorf("mail %d: unexpected coordinator news (want contact=%v): %s", mail, want, news)
	}
	board, err := e.Board(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range board["agents"].([]map[string]any) {
		if row["id"] == "worker" && row["status"] == core.StatusUnreachable {
			return alert
		}
	}
	t.Fatal("cloud seat no longer shown as unreachable")
	return 0
}

func readCloudContactFixture(t *testing.T, e *Engine, ctx context.Context, worker string, alert uint64) {
	t.Helper()
	if _, err := e.Inbox(ctx, worker); err != nil {
		t.Fatal("recipient read:", err)
	}
	if alert == 0 {
		return
	}
	r, err := e.query(ctx, func() core.Result {
		return core.Result{"closed": !e.state.Contacts[alert].ResolvedAt.IsZero()}
	})
	if err != nil || r["closed"] != true {
		t.Fatalf("setup: reading the first mail did not close its alert: %v (%v)", r, err)
	}
}
