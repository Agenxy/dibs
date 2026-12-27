// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// Account spelling is a fixture input captured before Run, not an OS account
// switch or a native-custody proof. The actual binding op selects the owner;
// both the raw writer and authenticated query paths must use that same owner.
func TestHumanAuthorityBoundOwnerUnderDifferentServingAccount(t *testing.T) {
	for _, protected := range []bool{false, true} {
		mode := "off"
		if protected {
			mode = "protected"
		}
		for _, cache := range []string{"cold", "warm"} {
			for _, action := range []string{"send", "update", "answer", "read", "observe", "host_list"} {
				t.Run(mode+"/"+cache+"/"+action, func(t *testing.T) {
					e, person, token, log := boundAuthorityFixture(t, protected)
					if e.HumanIdentity() != person {
						t.Fatal("setup bound owner was not resolved under the other account")
					}
					peer, err := e.Do(t.Context(), &core.Op{
						Kind: core.OpRegister, Name: "bound-authority-peer", Nonce: "bound-authority-peer-fixture",
					})
					if err != nil || peer["agent_id"] == nil || peer["token"] == nil {
						t.Fatal("setup peer registration failed:", err)
					}
					mail, err := e.Do(t.Context(), &core.Op{
						Kind: core.OpSendMessage, Token: peer["token"].(string), To: person,
						MsgType: core.MsgQuestion, Body: "fixture bound-owner question",
					})
					serial, hasSerial := mail["msg_serial"].(uint64)
					if err != nil || !hasSerial || serial == 0 {
						t.Fatal("setup question was not actually addressed to the bound owner:", err)
					}
					if cache == "warm" {
						id, bearer, err := e.HumanAgent(t.Context())
						if err != nil || id != person || bearer == "" {
							t.Fatal("setup recipient cache did not recover the bound owner:", err)
						}
						// Recipient reattachment can rotate a credential when its
						// activation metadata changes. Exercise the valid current
						// bearer, not a token already retired by normal setup.
						token = bearer
					}
					before, err := e.query(t.Context(), func() core.Result {
						question := e.state.Messages[serial]
						actor := e.state.AgentByToken(token)
						if question == nil || question.To != person || question.Type != core.MsgQuestion ||
							actor == nil || actor.ID != person || !actor.IsAdmin() {
							return core.Result{"invalid_question": true}
						}
						e.human.mu.Lock()
						cold := e.human.agent == "" && e.human.token == ""
						e.human.mu.Unlock()
						if cache == "cold" && !cold {
							return core.Result{"unexpected_cache": true}
						}
						return core.Result{"serial": e.state.Serial, "rows": len(e.state.Agents), "ops": len(log.ops)}
					})
					if err != nil || before["unexpected_cache"] == true || before["invalid_question"] == true {
						t.Fatal("setup did not retain the bound question and expected recipient cache:", err)
					}
					err = exerciseBoundAuthority(t.Context(), e, token, peer["agent_id"].(string), serial, action)
					if protected {
						var refusal *core.Error
						if !errors.As(err, &refusal) || refusal.Code != "E_HUMAN_AUTHORITY" || refusal.Hint == "" {
							t.Errorf("bound legacy bearer bypassed protected admission: %v", err)
						}
						after, queryErr := e.query(t.Context(), func() core.Result {
							return core.Result{"serial": e.state.Serial, "rows": len(e.state.Agents), "ops": len(log.ops)}
						})
						if queryErr != nil || !reflect.DeepEqual(before, after) {
							t.Error("refused bound bearer mutated or ledgered state:", queryErr)
						}
					} else if err != nil {
						t.Error("normal constructor changed the existing bound-owner action:", err)
					}
					if _, err := e.InboxFor(t.Context(), peer["token"].(string)); err != nil {
						t.Error("ordinary coordination reader was also refused:", err)
					}
				})
			}
		}
	}
}

func exerciseBoundAuthority(ctx context.Context, e *Engine, token, peer string, serial uint64, action string) error {
	var err error
	switch action {
	case "send":
		_, err = e.Do(ctx, &core.Op{
			Kind: core.OpSendMessage, Token: token, To: peer,
			MsgType: core.MsgNotify, Body: "fixture bound-owner reply",
		})
	case "update":
		_, err = e.Do(ctx, &core.Op{Kind: core.OpUpdate, Token: token, Name: "renamed-bound-owner-fixture"})
	case "answer":
		_, err = e.Do(ctx, &core.Op{Kind: core.OpRespond, Token: token, MsgSerial: serial, Disposition: "answer", Body: "fixture"})
	case "read":
		_, err = e.InboxFor(ctx, token)
	case "observe":
		_, _, err = e.SubscribeInfo(ctx, token)
	case "host_list":
		_, err = e.HostCredentialByAgent(ctx, token, "list", "", "")
	default:
		return errors.New("unknown bound-authority fixture action")
	}
	return err
}

func boundAuthorityFixture(t *testing.T, protected bool) (*Engine, string, string, *memLedger) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DIBS_DIR", filepath.Join(home, "fixture-profile"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("DIBS_NOTIFY", "")
	st := core.NewState("bound-authority-board", core.DefaultLimits())
	now := time.Now()
	person := recordLegacyPerson(t, st, "original-operator-fixture", now)
	previous := st.Agents[person].Token
	for _, op := range []*core.Op{
		{Kind: core.OpGrantRole, To: person, Mode: core.RoleAdmin},
		{
			Kind: core.OpBindBoardHuman, HumanBindingOffline: true,
			HumanBinding: &core.HumanBinding{Row: person, Created: st.Agents[person].CreatedSerial},
			NewToken:     strings.Repeat("a", 64), MintedNonce: "human:" + strings.Repeat("b", 64),
		},
	} {
		if err := st.Admit(op); err != nil {
			t.Fatal("setup binding admission:", err)
		}
		if _, _, err := st.Apply(op, now); err != nil {
			t.Fatal("setup binding apply:", err)
		}
	}
	row := st.BoundHuman()
	if row == nil || row.ID != person || !row.IsAdmin() || st.AgentByToken(previous) != nil {
		t.Fatal("setup did not bind the selected historical admin and retire its prior bearer")
	}
	log := &memLedger{}
	var e *Engine
	if protected {
		e = NewWithHumanAuthorityForTest(st, log, deadProber{},
			core.HumanAuthorityPolicy{Protected: true, BoardID: st.NodeID, Generation: 1})
	} else {
		e = New(st, log, deadProber{})
	}
	e.SetHumanNotifier(noContactDesktop{})
	// Existing in-package binding fixtures use this construction-time seam.
	// No environment lookup or account query runs on the single writer.
	e.human.legacyNonce = "human:different-serving-account-fixture"
	if st.Nonces[e.human.legacyNonce] != "" || row.Nonce == e.human.legacyNonce {
		t.Fatal("setup serving account accidentally identifies the bound row")
	}
	ctx, cancel := context.WithCancel(t.Context())
	go e.Run(ctx)
	t.Cleanup(func() { cancel(); <-e.Done() })
	return e, person, row.Token, log
}
