// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func humanName() string { return humanLabel(humanOSName()) }

func TestServingAccountChangeRequiresAnOperatorBinding(t *testing.T) {
	st := core.NewState("operator-board", core.DefaultLimits())
	now := time.Now()
	person := recordLegacyPerson(t, st, "source-operator", now)
	e, ctx := startHumanBindingEngine(t, st, "human:destination-operator")
	_, agent := regFor(t, e, ctx, "agent")
	var before uint64
	onLoop(t, ctx, e, func(st *core.State) { before = st.Serial })
	if health, err := e.HumanBindingHealth(ctx); err != nil || !health.BlocksActions || health.ExtraRows != 1 {
		t.Fatalf("wrong unbound-board health: %+v, %v", health, err)
	}
	_, _, err := e.HumanAgent(ctx)
	var fault *core.Error
	if !errors.As(err, &fault) || fault.Code != "E_HUMAN_BINDING" {
		t.Fatalf("operator action should require binding: %v", err)
	}
	if _, err := e.Do(ctx, &core.Op{
		Kind: core.OpSendMessage, Token: agent, To: core.HumanActor, MsgType: core.MsgQuestion, Body: "question",
	}); err == nil || !strings.Contains(err.Error(), "E_HUMAN_BINDING") {
		t.Fatalf("operator-addressed mail should require binding: %v", err)
	}
	if e.HumanIdentity() != "" {
		t.Fatal("the destination chose an unconfirmed row")
	}
	onLoop(t, ctx, e, func(st *core.State) {
		if st.Serial != before || len(st.Agents) != 2 || st.Agents[person] == nil {
			t.Error("binding refusal changed the board or added a row")
		}
	})
}

func TestCurrentAccountStillFindsItsOperatorWithHistoricalRows(t *testing.T) {
	st := core.NewState("operator-board", core.DefaultLimits())
	now := time.Now()
	person := recordLegacyPerson(t, st, "current-operator", now)
	recordLegacyPerson(t, st, "other-operator", now)
	e, ctx := startHumanBindingEngine(t, st, "human:current-operator")
	if health, err := e.HumanBindingHealth(ctx); err != nil || health.BlocksActions || health.ExtraRows != 1 {
		t.Fatalf("wrong same-account health: %+v, %v", health, err)
	}
	if id, _, err := e.HumanAgent(ctx); err != nil || id != person {
		t.Fatalf("same-account action lost its operator mailbox: %q, %v", id, err)
	}
}

func TestOperatorBindingWorksOnEitherServingAccount(t *testing.T) {
	for _, account := range []string{"human:destination-operator", "human:source-operator"} {
		t.Run(account, func(t *testing.T) {
			st := core.NewState("operator-board", core.DefaultLimits())
			now := time.Now()
			person := recordLegacyPerson(t, st, "source-operator", now)
			row := st.Agents[person]
			previousBearer := row.Token
			op := &core.Op{
				Kind: core.OpBindBoardHuman, HumanBindingOffline: true,
				HumanBinding: &core.HumanBinding{Row: row.ID, Created: row.CreatedSerial},
				NewToken:     strings.Repeat("a", 64), MintedNonce: "human:" + strings.Repeat("b", 64),
			}
			if err := st.Admit(op); err != nil {
				t.Fatal(err)
			}
			if _, _, err := st.Apply(op, now); err != nil {
				t.Fatal(err)
			}
			if st.AgentByToken(previousBearer) != nil {
				t.Fatal("the previous operator credential is still recognized")
			}
			e, ctx := startHumanBindingEngine(t, st, account)
			if e.HumanIdentity() != person {
				t.Fatal("bound identity did not resolve before operator action")
			}
			if id, _, err := e.HumanAgent(ctx); err != nil || id != person {
				t.Fatalf("bound operator action used the wrong row: %q, %v", id, err)
			}
		})
	}
}

func TestOrdinaryRegistrationRefusesReserveNamespaces(t *testing.T) {
	e, ctx := startHumanBindingEngine(t, core.NewState("operator-board", core.DefaultLimits()), "human:serving-account")
	for _, nonce := range []string{"human:former-account", "system:reserved-fixture"} {
		for _, kind := range []string{core.OpRegister, core.OpResume} {
			op := &core.Op{Kind: kind, Name: "fixture", Nonce: nonce, ResumeID: "fixture-resume"}
			if _, err := e.Do(ctx, op); !errors.Is(err, core.ErrHumanIdentity) {
				t.Errorf("%s did not enforce the reserved namespace: %v", kind, err)
			}
		}
	}
	onLoop(t, ctx, e, func(st *core.State) {
		if len(st.Agents) != 0 {
			t.Error("reserved registrations created a row")
		}
	})
}

func TestArchivedOperatorMailboxStaysReservedAfterAccountChange(t *testing.T) {
	st := core.NewState("operator-board", core.DefaultLimits())
	id := recordLegacyPerson(t, st, "retained-operator", time.Now())
	st.Agents[id].Status, st.Agents[id].Nonce = core.StatusArchived, ""
	e, ctx := startHumanBindingEngine(t, st, "human:new-account")
	coordinator, token := regFor(t, e, ctx, "coordinator-fixture")
	onLoop(t, ctx, e, func(st *core.State) { st.Agents[coordinator].Role = core.RoleAdmin })
	if _, err := e.Do(ctx, &core.Op{Kind: core.OpAdoptAgent, Token: token, To: id}); !errors.Is(err, core.ErrHumanMailboxIsTheirs) {
		t.Fatalf("archive permitted a mailbox move: %v", err)
	}
	if _, err := e.MergeAgents(ctx, token, id, coordinator, MergeOptions{DryRun: true}); err == nil {
		t.Fatal("merge preview accepted a reserved archive")
	}
}

func recordLegacyPerson(t *testing.T, st *core.State, label string, now time.Time) string {
	t.Helper()
	r, _, err := st.Apply(&core.Op{
		Kind: core.OpRegister, Name: label, AgentKind: core.KindPersistent,
		Nonce: "human:" + label, NewToken: label + "-fixture-bearer",
	}, now)
	if err != nil {
		t.Fatalf("record fixture operator: %v", err)
	}
	return r["agent_id"].(string)
}

func startHumanBindingEngine(t *testing.T, state *core.State, account string) (*Engine, context.Context) {
	t.Helper()
	e := New(state, &memLedger{}, deadProber{})
	e.human.legacyNonce = account
	ctx, cancel := context.WithCancel(context.Background())
	go e.Run(ctx)
	t.Cleanup(func() { cancel(); <-e.Done() })
	return e, ctx
}
