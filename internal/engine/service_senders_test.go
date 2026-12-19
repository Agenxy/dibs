// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

func serviceEngineFixture(t *testing.T) (*Engine, context.Context, *memLedger, string) {
	t.Helper()
	led := &memLedger{}
	e := New(core.NewState("service-fixture", core.DefaultLimits()), led, deadProber{})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { e.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	res, err := e.Do(ctx, &core.Op{Kind: core.OpRegister, Name: "admin", Nonce: "fixture-admin"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.GrantRole(ctx, "admin", core.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"receiver", "outside"} {
		if _, err = e.Do(ctx, &core.Op{Kind: core.OpRegister, Name: name, Nonce: "fixture-" + name}); err != nil {
			t.Fatal(err)
		}
	}
	return e, ctx, led, res["token"].(string)
}

func mintServiceFixture(t *testing.T, e *Engine, ctx context.Context, token string) (context.Context, string) {
	t.Helper()
	res, err := e.ServiceSendersByAgent(ctx, token, "add", "", "job service", []string{"receiver"}, false)
	if err != nil {
		t.Fatal(err)
	}
	credential := res["credential"].(string)
	service, err := e.AuthenticateService(ctx, credential)
	if err != nil {
		t.Fatal(err)
	}
	return service, credential
}

func TestServiceWriterRejectsQueriesForgeryEffectsAndRevokedInFlightPrincipal(t *testing.T) {
	e, ctx, led, admin := serviceEngineFixture(t)
	service, credential := mintServiceFixture(t, e, ctx, admin)
	length := func() int {
		n := 0
		onLoop(t, ctx, e, func(*core.State) { n = len(led.ops) })
		return n
	}
	before := length()
	called := false
	if _, err := e.query(service, func() core.Result { called = true; return core.Result{} }); err == nil || called {
		t.Fatal("service authority reached a writer closure")
	}
	p, _ := ServicePrincipalFrom(service)
	for _, tc := range []struct {
		ctx context.Context
		op  core.Op
	}{
		{ctx, core.Op{Kind: core.OpServiceNotify, ServiceID: p.ID, ServicePrincipal: p, To: "receiver", MsgType: core.MsgNotify, Body: "forged context"}},
		{service, core.Op{Kind: core.OpSendMessage, Token: admin, To: "receiver", MsgType: core.MsgNotify, Body: "agent token"}},
		{service, core.Op{Kind: core.OpServiceNotify, ServiceID: p.ID, To: "outside", MsgType: core.MsgNotify, Body: "wrong target"}},
		{service, core.Op{Kind: core.OpServiceNotify, ServiceID: p.ID, To: "receiver", MsgType: core.MsgNotify, Body: "grant", Grant: core.RoleAdmin}},
		{service, core.Op{Kind: core.OpServiceNotify, ServiceID: p.ID, To: "human", MsgType: core.MsgNotify, Body: "no human preparation"}},
	} {
		op := tc.op
		_, err := e.Do(tc.ctx, &op)
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Hint == "" {
			t.Fatalf("scope not refused with hint: %v", err)
		}
	}
	if length() != before {
		t.Fatal("denied input appended an op")
	}
	if _, err := e.ServiceNotify(service, "receiver", "allowed", "", "event1"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ServiceSendersByAgent(ctx, admin, "revoke", p.ID, "", nil, false); err != nil {
		t.Fatal(err)
	}
	before = length()
	if _, err := e.ServiceNotify(service, "receiver", "authenticated before revoke", "", "event2"); err == nil {
		t.Fatal("writer accepted previously authenticated revoked issuance")
	}
	if _, err := e.AuthenticateService(ctx, credential); err == nil {
		t.Fatal("revoked credential authenticated")
	}
	if length() != before {
		t.Fatal("revoked send appended")
	}
	onLoop(t, ctx, e, func(st *core.State) {
		if st.Agents[p.ID] != nil || st.Agents["human"] != nil {
			t.Error("service/denied human input created an ordinary row")
		}
		for _, op := range led.ops {
			encoded, err := json.Marshal(op)
			if err != nil {
				t.Error(err)
			}
			if strings.Contains(string(encoded), credential) {
				t.Error("credential reached the ledger")
			}
		}
	})
}

func TestServiceNotifyPreservesRealJoinedRecipientWake(t *testing.T) {
	e, ctx, _, admin := serviceEngineFixture(t)
	wakes, release, err := e.AttachHostBridgeCapabilities("remote-host", []string{"codex"}, nil, 3, false, false, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	if _, err := e.Do(ctx, &core.Op{
		Kind: core.OpRegister, Name: "joined-receiver", Nonce: "fixture-joined-receiver",
		SessionID: testcodexipc.Thread, Agent: &core.AgentInfo{Harness: "Codex", Surface: harnessenv.ChatGPTApp, HostID: "remote-host"},
	}); err != nil {
		t.Fatal(err)
	}
	minted, err := e.ServiceSendersByAgent(ctx, admin, "add", "", "job service", []string{"joined-receiver"}, false)
	if err != nil {
		t.Fatal(err)
	}
	service, err := e.AuthenticateService(ctx, minted["credential"].(string))
	if err != nil {
		t.Fatal(err)
	}
	serviceID := minted["service_id"].(string)
	sent, err := e.ServiceNotify(service, "joined-receiver", "service wake proof", "", "wake-event")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case wake := <-wakes:
		if wake.Agent != "joined-receiver" || wake.From != serviceID || wake.MsgType != core.MsgNotify {
			t.Fatalf("wrong recipient wake: %+v", wake)
		}
		if !e.ReportWakeResult(WakeResult{ID: wake.ID, Host: "remote-host", OK: true, NativeDelivery: "settled"}) {
			t.Fatal("wake report refused")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("permitted service notify did not reach normal joined recipient wake")
	}
	onLoop(t, ctx, e, func(st *core.State) {
		m := st.Messages[sent["msg_serial"].(uint64)]
		if m == nil || m.From != serviceID || m.To != "joined-receiver" || st.Agents[serviceID] != nil {
			t.Error("lost provenance or manufactured service mailbox")
		}
	})
}

func TestServiceMintCannotCaptureFormerAgentAlias(t *testing.T) {
	e, ctx, _, admin := serviceEngineFixture(t)
	registered, err := e.Do(ctx, &core.Op{Kind: core.OpRegister, Name: "alias-owner", Nonce: "alias-owner-nonce"})
	if err != nil {
		t.Fatal(err)
	}
	token := registered["token"].(string)
	for _, name := range []string{"retained-label", "current-label"} {
		if _, err := e.Do(ctx, &core.Op{Kind: core.OpUpdate, Token: token, Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"retained-label", "alias-owner"} {
		_, err := e.ServiceSendersByAgent(ctx, admin, "add", "", name, []string{"receiver"}, false)
		var domain *core.Error
		if !errors.As(err, &domain) || domain.Code != "E_SERVICE_ADDRESS" {
			t.Fatalf("mint captured a retained alias: %v", err)
		}
	}
}

func TestServiceWriterFencesActualOldLedgerReader(t *testing.T) {
	fixture := openLinkFenceLedger(t, "service-writer-reader")
	if _, err := fixture.engine.Do(fixture.ctx, &core.Op{Kind: core.OpRegister, Name: "recipient"}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.engine.ServiceSendersByHuman(fixture.ctx, "add", "", "Job", []string{"recipient"}, false); err != nil {
		t.Fatal(err)
	}
	fixture.close(t)
	if old := os.Getenv("DIBS_TEST_SERVICE_OLD_DAEMON"); old != "" {
		out, err := oldReaderPreflight(t, old, fixture.dir, fixture.ledgerPath())
		t.Logf("old reader of actual service mint: %v %s", err, out)
		if err == nil || !strings.Contains(out, core.FeatureServiceSenders) || !strings.Contains(out, "upgrade dibd") {
			t.Fatalf("production writer did not fence the old reader: %v %s", err, out)
		}
	}
}

func TestServiceGrantSurvivesSameRecipientIncarnationResume(t *testing.T) {
	e, ctx, _, admin := serviceEngineFixture(t)
	service, _ := mintServiceFixture(t, e, ctx, admin)
	res, err := e.Do(ctx, &core.Op{Kind: core.OpResume, Nonce: "fixture-receiver", ResumeID: "fixture-resume"})
	if err != nil || res["token"] == nil {
		t.Fatal("setup: recipient did not resume", err)
	}
	if _, err := e.ServiceNotify(service, "receiver", "same incarnation after resume", "", "resume-event"); err != nil {
		t.Fatal("same-incarnation resume invalidated an immutable grant", err)
	}
}

func TestServicePagingGrantUsesNormalContactPath(t *testing.T) {
	for _, granted := range []bool{false, true} {
		t.Run(map[bool]string{false: "denied", true: "granted"}[granted], func(t *testing.T) {
			e, ctx, led, admin := servicePagingEngineFixture(t)
			minted, err := e.ServiceSendersByAgent(ctx, admin, "add", "", "pager", []string{"receiver"}, granted)
			if err != nil {
				t.Fatal("mint setup", err)
			}
			service, err := e.AuthenticateService(ctx, minted["credential"].(string))
			if err != nil {
				t.Fatal("authentication setup", err)
			}
			var before int
			onLoop(t, ctx, e, func(st *core.State) {
				before = len(led.ops)
			})
			res, err := e.ServiceNotify(service, "receiver", "operational alert", "urgent", "paging-event")
			if granted && err != nil {
				t.Fatal("granted priority failed", err)
			}
			if !granted {
				var domain *core.Error
				if !errors.As(err, &domain) || domain.Code != "E_SERVICE_SCOPE" || !strings.Contains(domain.Hint, "may_alert_human") {
					t.Fatalf("ungranted priority must refuse with corrective hint: %v", err)
				}
			}
			if granted {
				waitServiceContact(t, e, ctx)
			}
			onLoop(t, ctx, e, func(st *core.State) {
				if !granted && (len(led.ops) != before || len(st.Messages) != 0 || len(st.Contacts) != 0) {
					t.Error("denied paging changed replayable state or human contact")
				}
				if granted {
					msg := st.Messages[res["msg_serial"].(uint64)]
					if msg == nil || msg.RequestPriority != "urgent" || len(st.Contacts) == 0 {
						t.Error("granted service priority did not follow ordinary high-priority contact")
					}
				}
			})
		})
	}
}

func servicePagingEngineFixture(t *testing.T) (*Engine, context.Context, *memLedger, string) {
	t.Helper()
	st := core.NewState("paging-fixture", core.DefaultLimits())
	old := time.Now().Add(-time.Hour)
	for _, id := range []string{"admin", "receiver"} {
		if _, _, err := st.Apply(&core.Op{
			Kind: core.OpRegister, Name: id,
			NewToken: id + "-token", AgentKind: core.KindPersistent, Nonce: id + "-nonce",
			SessionID: "fixture-session-" + id,
		}, old); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := st.Apply(&core.Op{Kind: core.OpGrantRole, To: "admin", Mode: core.RoleAdmin}, old); err != nil {
		t.Fatal(err)
	}
	st.Agents["receiver"].Status = core.StatusDormant
	led := &memLedger{}
	e := New(st, led, deadProber{})
	e.SetHumanNotifier(noContactDesktop{})
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { e.Run(ctx); close(done) }()
	t.Cleanup(func() { stop(); <-done })
	return e, ctx, led, "admin-token"
}

func waitServiceContact(t *testing.T, e *Engine, ctx context.Context) {
	t.Helper()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		found := false
		onLoop(t, ctx, e, func(st *core.State) { found = len(st.Contacts) > 0 })
		if found {
			return
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatal("granted priority never reached the ordinary contact path")
		}
	}
}
