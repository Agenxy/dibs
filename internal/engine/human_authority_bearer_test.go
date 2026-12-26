// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"errors"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestHumanAuthorityProtectedSavedBearerRefusesAtWriterIngress(t *testing.T) {
	for _, mode := range []string{"warm", "cold"} {
		for _, action := range []string{"send", "update", "answer", "read", "observe"} {
			t.Run(mode+"/"+action, func(t *testing.T) {
				e := humanAuthorityInternalFixture(t)
				target, err := e.Do(t.Context(), &core.Op{Kind: core.OpRegister, Name: "fixture-target", Nonce: "fixture-target"})
				if err != nil || target["agent_id"] == nil {
					t.Fatal("fixture target registration failed")
				}
				// Recipient creation remains legitimate; holding its saved bearer
				// must not let a legacy caller act as the person afterwards.
				human, token, err := e.HumanAgent(t.Context())
				if err != nil || human == "" || token == "" {
					t.Fatal("fixture did not mint its human recipient")
				}
				before, err := e.query(t.Context(), func() core.Result {
					if mode == "cold" {
						e.human.mu.Lock()
						e.human.agent, e.human.token = "", ""
						e.human.mu.Unlock()
					}
					return core.Result{"serial": e.state.Serial}
				})
				if err != nil {
					t.Fatal(err)
				}
				switch action {
				case "send":
					_, err = e.Do(t.Context(), &core.Op{
						Kind: core.OpSendMessage, Token: token,
						To: target["agent_id"].(string), MsgType: core.MsgNotify, Body: "fixture",
					})
				case "update":
					_, err = e.Do(t.Context(), &core.Op{Kind: core.OpUpdate, Token: token, Name: "renamed-fixture"})
				case "answer":
					_, err = e.Do(t.Context(), &core.Op{Kind: core.OpRespond, Token: token, MsgSerial: 1, Disposition: "approve"})
				case "read":
					_, err = e.InboxFor(t.Context(), token)
				case "observe":
					_, _, err = e.SubscribeInfo(t.Context(), token)
				}
				var refused *core.Error
				if !errors.As(err, &refused) || refused.Code != "E_HUMAN_AUTHORITY" || refused.Hint == "" {
					t.Errorf("saved human bearer was not refused: %v", err)
				}
				after, err := e.query(t.Context(), func() core.Result { return core.Result{"serial": e.state.Serial} })
				if err != nil || after["serial"] != before["serial"] {
					t.Fatal("refused saved bearer mutated replayable state")
				}
				if _, err := e.InboxFor(t.Context(), target["token"].(string)); err != nil {
					t.Fatalf("ordinary coordination caller was also refused: %v", err)
				}
			})
		}
	}
}

func TestHumanAuthorityProtectedRawPrivilegeOpsRefuseBeforeMutation(t *testing.T) {
	for _, name := range []string{"role", "host", "service", "permission", "relocation"} {
		t.Run(name, func(t *testing.T) {
			e := humanAuthorityInternalFixture(t)
			reg, err := e.Do(t.Context(), &core.Op{Kind: core.OpRegister, Name: "fixture-target", Nonce: "fixture-target"})
			if err != nil || reg["agent_id"] == nil {
				t.Fatal("fixture target registration failed")
			}
			var op *core.Op
			switch name {
			case "role":
				op = &core.Op{Kind: core.OpGrantRole, To: reg["agent_id"].(string), Mode: core.RoleCoordinator, RoleByHuman: true}
			case "host":
				op = &core.Op{Kind: core.OpHostCredentialRevoke, HostAdmin: true, HostCredential: &core.HostCredential{HostID: "missing-fixture"}}
			case "service":
				op = &core.Op{Kind: core.OpServiceRevoke, ServiceAdmin: true, ServiceID: "missing-fixture"}
			case "permission":
				op = &core.Op{Kind: core.OpGrantPermission, To: reg["agent_id"].(string), Mode: core.PermQueueOrderLock}
			case "relocation":
				op = &core.Op{Kind: core.OpRelocateByHuman, To: reg["agent_id"].(string), Mode: "missing-fixture"}
			}
			before, err := e.query(t.Context(), func() core.Result { return core.Result{"serial": e.state.Serial} })
			if err != nil {
				t.Fatal(err)
			}
			_, err = e.Do(t.Context(), op)
			var refused *core.Error
			want := "E_HUMAN_AUTHORITY"
			if name == "service" {
				// This raw operation has no route past the existing service scope
				// gate. Keep that refusal; test the real human query path below.
				want = "E_SERVICE_SCOPE"
			}
			if !errors.As(err, &refused) || refused.Code != want || refused.Hint == "" {
				t.Errorf("raw privilege operation was not refused: %v", err)
			}
			after, err := e.query(t.Context(), func() core.Result { return core.Result{"serial": e.state.Serial} })
			if err != nil || after["serial"] != before["serial"] || e.HumanIdentity() != "" {
				t.Fatal("refused privilege operation mutated the board or minted the human")
			}
		})
	}
}

func TestHumanAuthorityProtectedHumanManagementQueriesRefuse(t *testing.T) {
	for _, name := range []string{"host_credentials", "service_senders"} {
		t.Run(name, func(t *testing.T) {
			e := humanAuthorityInternalFixture(t)
			var err error
			if name == "host_credentials" {
				_, err = e.HostCredentialByHuman(t.Context(), "list", "", "")
			} else {
				_, err = e.ServiceSendersByHuman(t.Context(), "list", "", "", nil, false)
			}
			var refused *core.Error
			if !errors.As(err, &refused) || refused.Code != "E_HUMAN_AUTHORITY" || refused.Hint == "" {
				t.Fatalf("human management query bypassed admission: %v", err)
			}
		})
	}
}

func TestHumanAuthorityOffOpAdmissionDoesNotNeedState(t *testing.T) {
	// OFF must remain neutral even at an existing zero-value ingress guard.
	// Classifying a protected actor must not add a state lookup to this path.
	e := &Engine{}
	if err := e.admitHumanAuthorityOpLocked(&core.Op{Kind: "unknown-fixture-op", Token: "fixture-token"}); err != nil {
		t.Fatal(err)
	}
}

func TestHumanAuthorityProtectedSavedAdminBearerCannotMintHostCredential(t *testing.T) {
	e := humanAuthorityInternalFixture(t)
	human, token, err := e.HumanAgent(t.Context())
	if err != nil || human == "" || token == "" {
		t.Fatal("fixture human recipient was not created")
	}
	// This models an admin role already present in an older ledger. It does
	// not prove a protected runtime grant, independent helper, or trusted seat.
	before, err := e.query(t.Context(), func() core.Result {
		op := &core.Op{Kind: core.OpGrantRole, To: human, Mode: core.RoleAdmin}
		if err := e.state.Admit(op); err != nil {
			return core.Result{"error": err}
		}
		if _, err := e.applyAndLedger(op, time.Now()); err != nil {
			return core.Result{"error": err}
		}
		return core.Result{"serial": e.state.Serial, "admin": e.state.AgentByToken(token).IsAdmin()}
	})
	if err != nil || before["admin"] != true {
		t.Fatal("fixture saved bearer does not actually have its historical admin role")
	}
	_, err = e.HostCredentialByAgent(t.Context(), token, "add", "fixture-other-host", "fixture")
	var refused *core.Error
	if !errors.As(err, &refused) || refused.Code != "E_HUMAN_AUTHORITY" || refused.Hint == "" {
		t.Errorf("saved admin bearer bypassed the query-based host mutation: %v", err)
	}
	after, err := e.query(t.Context(), func() core.Result { return core.Result{"serial": e.state.Serial} })
	if err != nil || after["serial"] != before["serial"] {
		t.Fatal("refused saved admin bearer changed replayable state")
	}
}
