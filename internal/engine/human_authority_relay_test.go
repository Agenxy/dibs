// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/notify"
)

func relayAuthorityFixture(t *testing.T, protected bool, observe func(core.HumanAuthorityAction)) (*Engine, *memLedger) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DIBS_DIR", filepath.Join(home, "board"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("DIBS_NOTIFY", "")
	t.Setenv("DIBS_TEST_FORBID_APP_OPEN", "1")
	st, log := core.NewState("relay-authority", core.DefaultLimits()), &memLedger{}
	var e *Engine
	if protected {
		e = NewWithHumanAuthorityForTest(st, log, deadProber{}, core.HumanAuthorityPolicy{Protected: true, BoardID: st.NodeID, Generation: 1})
	} else {
		e = New(st, log, deadProber{})
	}
	e.humanAuthorityObserver = observe
	e.SetHumanNotifier(noContactDesktop{})
	ctx, cancel := context.WithCancel(t.Context())
	go e.Run(ctx)
	t.Cleanup(func() { cancel(); <-e.Done() })
	return e, log
}

func relayAuthorityMail(t *testing.T, e *Engine, kind string) uint64 {
	t.Helper()
	human, _, err := e.HumanAgent(t.Context())
	if err != nil {
		t.Fatal("recipient setup:", err)
	}
	r, err := e.Do(t.Context(), &core.Op{Kind: core.OpRegister, Name: "relay-sender", Nonce: "relay-sender"})
	if err != nil || r["token"] == nil {
		t.Fatalf("sender setup: %v %v", r, err)
	}
	r, err = e.Do(t.Context(), &core.Op{
		Kind: core.OpSendMessage, Token: r["token"].(string), To: human,
		MsgType: kind, Body: "private relay fixture",
	})
	if err != nil || r["msg_serial"] == nil {
		t.Fatalf("ordinary sender setup: %v %v", r, err)
	}
	return r["msg_serial"].(uint64)
}

func TestHumanAuthorityRelayAttachment(t *testing.T) {
	for _, protected := range []bool{false, true} {
		t.Run(map[bool]string{false: "off", true: "protected"}[protected], func(t *testing.T) {
			decisions := make(chan core.HumanAuthorityAction, 16)
			e, _ := relayAuthorityFixture(t, protected, func(a core.HumanAuthorityAction) { decisions <- a })
			feed, detach, err := e.AttachHumanRelay()
			if detach == nil {
				t.Fatal("attachment must always provide a safe detach")
			}
			defer detach()
			if protected {
				requireRelayAuthorityRefusal(t, err)
				if feed != nil || e.HumanRelays() != 0 {
					t.Error("refused attachment installed a subscription")
				}
			} else if err != nil || feed == nil || e.HumanRelays() != 1 {
				t.Fatalf("OFF attachment changed: feed=%v count=%d err=%v", feed != nil, e.HumanRelays(), err)
			}
			detach()
			detach()
			if e.HumanRelays() != 0 {
				t.Fatal("detach did not remove the relay")
			}
			requireRelayDecision(t, decisions, core.HumanAuthoritySession)
		})
	}
}

func TestHumanAuthorityRelayReadsAndReceipts(t *testing.T) {
	for _, protected := range []bool{false, true} {
		for _, action := range []string{"pending", "notice", "cleanup", "delivery", "receipt"} {
			t.Run(map[bool]string{false: "off", true: "protected"}[protected]+"/"+action, func(t *testing.T) {
				decisions := make(chan core.HumanAuthorityAction, 16)
				e, log := relayAuthorityFixture(t, protected, func(a core.HumanAuthorityAction) { decisions <- a })
				serial := relayAuthorityMail(t, e, core.MsgRequest)
				if action == "cleanup" {
					var token string
					// The sender withdraws its own request: no human authority is used.
					_, err := e.query(t.Context(), func() core.Result {
						token = e.state.Agents[e.state.Messages[serial].From].Token
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
					if _, err := e.Do(t.Context(), &core.Op{Kind: core.OpWithdrawMessage, Token: token, MsgSerial: serial}); err != nil {
						t.Fatal("withdraw setup:", err)
					}
				}
				snapshot := func() core.Result {
					t.Helper()
					r, err := e.query(t.Context(), func() core.Result {
						return core.Result{
							"serial": e.state.Serial, "ledger": len(log.ops), "human": e.humanIdentityLocked(),
							"state": e.state.Messages[serial].State, "posted": e.deliveryForHuman(e.state.Messages[serial]).Posted,
						}
					})
					if err != nil {
						t.Fatal(err)
					}
					return r
				}
				before := snapshot()
				var err error
				exposed := false
				switch action {
				case "pending":
					var notices []HumanNotice
					notices, err = e.PendingForHuman(t.Context())
					for _, n := range notices {
						exposed = exposed || n.Serial == serial && n.Body == "private relay fixture"
					}
				case "notice":
					var n HumanNotice
					var open bool
					n, open, err = e.HumanNoticeFor(t.Context(), serial)
					exposed = open && n.Serial == serial && n.Body == "private relay fixture"
				case "cleanup":
					var batch *NotificationCleanup
					batch, err = e.HumanCleanupForRelay(t.Context())
					exposed = batch != nil && len(batch.Serials) != 0
				case "delivery":
					err = e.ReportHumanDelivery(t.Context(), serial, "fixture-relay", "posted", "")
				case "receipt":
					err = e.ReportHumanReceipt(t.Context(), serial, "fixture-relay", notify.ReceiptData{State: "posted"}, "")
				}
				switch {
				case protected:
					requireRelayAuthorityRefusal(t, err)
					if exposed || !reflect.DeepEqual(before, snapshot()) {
						t.Error("refused relay operation exposed private state or changed receipt/ledger/identity")
					}
				case err != nil || !exposed && action != "delivery" && action != "receipt":
					t.Errorf("OFF relay operation changed: exposed=%v err=%v", exposed, err)
				case (action == "delivery" || action == "receipt") && snapshot()["posted"] != true:
					t.Error("OFF receipt did not record posting")
				}
				requireRelayDecision(t, decisions, core.HumanAuthoritySession)
			})
		}
	}
}

func TestHumanAuthorityRelayCommentOneDecision(t *testing.T) {
	decisions := make(chan core.HumanAuthorityAction, 16)
	e, _ := relayAuthorityFixture(t, false, func(a core.HumanAuthorityAction) { decisions <- a })
	serial := relayAuthorityMail(t, e, core.MsgRequest)
	if len(decisions) != 0 {
		t.Fatal("fixture setup unexpectedly exercised human authority")
	}
	if err := e.AnswerAsHuman(t.Context(), serial, "comment", "more detail"); err != nil {
		t.Fatal(err)
	}
	requireRelayDecision(t, decisions, core.HumanAuthorityAnswer)
}

func TestHumanAuthorityRelayAdmitBeforeQueryOrReceiptValidation(t *testing.T) {
	e, _ := relayAuthorityFixture(t, true, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := e.PendingForHuman(ctx)
	requireRelayAuthorityRefusal(t, err)
	_, _, err = e.HumanNoticeFor(ctx, 1)
	requireRelayAuthorityRefusal(t, err)
	_, err = e.HumanCleanupForRelay(ctx)
	requireRelayAuthorityRefusal(t, err)
	err = e.ReportHumanDelivery(ctx, 1, "", "invalid", "")
	requireRelayAuthorityRefusal(t, err)
	err = e.ReportHumanReceipt(ctx, 1, "", notify.ReceiptData{State: "invalid"}, "")
	requireRelayAuthorityRefusal(t, err)
}

func requireRelayDecision(t *testing.T, decisions chan core.HumanAuthorityAction, want core.HumanAuthorityAction) {
	t.Helper()
	var got []core.HumanAuthorityAction
	for len(decisions) != 0 {
		got = append(got, <-decisions)
	}
	if !reflect.DeepEqual(got, []core.HumanAuthorityAction{want}) {
		t.Errorf("decisions = %v, want exactly [%d]", got, want)
	}
}

func requireRelayAuthorityRefusal(t *testing.T, err error) {
	t.Helper()
	var denied *core.Error
	if !errors.As(err, &denied) || denied.Code != "E_HUMAN_AUTHORITY" || denied.Hint == "" {
		t.Errorf("relay did not return an actionable authority refusal: %v", err)
	}
}
