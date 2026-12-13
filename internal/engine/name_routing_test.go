// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"errors"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

// The thread ids a [wake.exec] resume command needs to name; any UUID shape.
const (
	liveThread  = "019b0000-0000-7000-8000-000000000001"
	cloudThread = "019b0000-0000-7000-8000-000000000002"
)

// Two live rows share a name and only one of them can be woken: mail sent to
// the name goes to that one, and the receipt says which id it reached.
//
// The board this repository saw: gpt-circuits-catalogue on a cloud-exec thread
// nothing can wake, and the live local seat beside it. The rows are built by
// hand for the reason TestAnAmbiguousNameIsRefusedAtTheDoorCallersUse gives:
// the front door cannot leave two namesakes with no row holding the name as an
// id in a few calls.
func TestSendToASharedNameReachesTheOnlyWakeableNamesake(t *testing.T) {
	e, ctx, cancel := runningEngine(t)
	defer cancel()
	e.SetWakeCommands(map[string]WakeCommand{"codex": {Argv: []string{"/bin/true", "{thread}"}}})
	_, peerTok := regFor(t, e, ctx, "peer")
	onLoop(t, ctx, e, func(s *core.State) {
		s.Agents["cat-old"] = &core.Agent{
			ID: "cat-old", Name: "catalogue", Status: core.StatusActive,
			CurrentSession: cloudThread,
			Agent:          &core.AgentInfo{Harness: "codex", Surface: harnessenv.ChatGPTCloudExec},
		}
		s.Agents["cat-new"] = &core.Agent{
			ID: "cat-new", Name: "catalogue", Status: core.StatusActive,
			CurrentSession: liveThread, Agent: &core.AgentInfo{Harness: "codex"},
		}
	})

	res, err := e.Do(ctx, &core.Op{
		Kind: core.OpSendMessage, Token: peerTok, To: "catalogue",
		MsgType: core.MsgNotify, Body: "which one?",
	})
	if err != nil {
		t.Fatalf("send to a shared name with one wakeable holder was refused: %v", err)
	}
	got, _ := e.query(ctx, func() core.Result {
		return core.Result{"old": len(e.state.Inbox("cat-old")), "new": len(e.state.Inbox("cat-new"))}
	})
	if got["new"] != 1 || got["old"] != 0 {
		t.Fatalf("mail went to the wrong namesake: inbox counts %v, want it on cat-new", got)
	}
	if addr, _ := res["addressed"].(string); !strings.Contains(addr, "cat-new") {
		t.Errorf("receipt does not name the id the mail reached: %q", addr)
	}
}

// When both namesakes can be woken, or neither can, Dibs still refuses rather
// than guessing, and the refusal lists the ids.
func TestSendToASharedNameStillRefusesWhenReachabilityDoesNotDecide(t *testing.T) {
	for _, tc := range []struct {
		name    string
		surface string
	}{
		{"both reachable", ""},
		{"neither reachable", harnessenv.ChatGPTCloudExec},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, ctx, cancel := runningEngine(t)
			defer cancel()
			e.SetWakeCommands(map[string]WakeCommand{"codex": {Argv: []string{"/bin/true", "{thread}"}}})
			_, peerTok := regFor(t, e, ctx, "peer")
			onLoop(t, ctx, e, func(s *core.State) {
				for i, id := range []string{"sol-2", "sol-3"} {
					thread := []string{liveThread, cloudThread}[i]
					s.Agents[id] = &core.Agent{
						ID: id, Name: "sol", Status: core.StatusActive, CurrentSession: thread,
						Agent: &core.AgentInfo{Harness: "codex", Surface: tc.surface},
					}
				}
			})
			_, err := e.Do(ctx, &core.Op{
				Kind: core.OpSendMessage, Token: peerTok, To: "sol",
				MsgType: core.MsgNotify, Body: "which sol?",
			})
			var ce *core.Error
			if !errors.As(err, &ce) || ce.Code != "E_AMBIGUOUS_AGENT" ||
				!strings.Contains(ce.Hint, "sol-2") || !strings.Contains(ce.Hint, "sol-3") {
				t.Fatalf("err = %v, want E_AMBIGUOUS_AGENT naming both ids", err)
			}
		})
	}
}

// The exact id still wins, even when it names the dead row: an address that
// worked yesterday keeps meaning the same row. But the sender is told, in a
// field no other note can replace, that nothing will wake it, and which live
// namesake it probably meant.
func TestSendToACloudBoundRowWarnsTheSenderAndNamesTheLiveNamesake(t *testing.T) {
	e, ctx, cancel := runningEngine(t)
	defer cancel()
	e.SetWakeCommands(map[string]WakeCommand{"codex": {Argv: []string{"/bin/true", "{thread}"}}})
	_, peerTok := regFor(t, e, ctx, "peer")
	onLoop(t, ctx, e, func(s *core.State) {
		s.Agents["catalogue"] = &core.Agent{
			ID: "catalogue", Name: "catalogue", Status: core.StatusActive,
			CurrentSession: cloudThread,
			Agent:          &core.AgentInfo{Harness: "codex", Surface: harnessenv.ChatGPTCloudExec},
		}
		s.Agents["catalogue-2"] = &core.Agent{
			ID: "catalogue-2", Name: "catalogue", Status: core.StatusActive,
			CurrentSession: liveThread, Agent: &core.AgentInfo{Harness: "codex"},
		}
	})

	res, err := e.Do(ctx, &core.Op{
		Kind: core.OpSendMessage, Token: peerTok, To: "catalogue",
		MsgType: core.MsgNotify, Body: "hello",
	})
	if err != nil {
		t.Fatalf("send by exact id was refused: %v", err)
	}
	got, _ := e.query(ctx, func() core.Result { return core.Result{"n": len(e.state.Inbox("catalogue"))} })
	if got["n"] != 1 {
		t.Fatalf("the exact id did not win: %v", got)
	}
	warn, _ := res["unwakeable"].(string)
	if !strings.Contains(warn, "cannot wake") || !strings.Contains(warn, "catalogue-2") ||
		!strings.Contains(warn, "by id") {
		t.Errorf("sender not told the row is unwakeable and which namesake can be woken: %q", warn)
	}

	// And a row with a local binding draws no such warning.
	res, err = e.Do(ctx, &core.Op{
		Kind: core.OpSendMessage, Token: peerTok, To: "catalogue-2",
		MsgType: core.MsgNotify, Body: "hello",
	})
	if err != nil {
		t.Fatal(err)
	}
	if w, ok := res["unwakeable"]; ok {
		t.Errorf("a wakeable recipient was reported unwakeable: %v", w)
	}
}

// register warns, and does not refuse, when the name it was given is already
// another open row's name: it names that row and says what a peer's send to the
// name now does, which is the half name_taken left out.
func TestRegisterWarnsWhenTheNameIsAnotherOpenRowsName(t *testing.T) {
	e, ctx, cancel := runningEngine(t)
	defer cancel()
	onLoop(t, ctx, e, func(s *core.State) {
		s.Agents["cat-old"] = &core.Agent{ID: "cat-old", Name: "catalogue", Status: core.StatusDormant}
	})
	res, err := e.Do(ctx, &core.Op{
		Kind: core.OpRegister, Name: "catalogue", AgentKind: core.KindPersistent,
		Nonce: "nonce-cat-new", NewToken: "tok-cat-new",
	})
	if err != nil || res["agent_id"] == nil {
		t.Fatalf("register with a shared name must succeed (advisory): %v %v", res, err)
	}
	note, _ := res["name_taken"].(string)
	if !strings.Contains(note, "cat-old (dormant)") || !strings.Contains(note, "now reaches you, not them") {
		t.Errorf("register did not name the other holder of the name: %q (result %v)", note, res)
	}

	// A closed row is history, not a namesake.
	onLoop(t, ctx, e, func(s *core.State) {
		s.Agents["dog-old"] = &core.Agent{ID: "dog-old", Name: "dog", Status: core.StatusClosed}
	})
	res, err = e.Do(ctx, &core.Op{
		Kind: core.OpRegister, Name: "dog", AgentKind: core.KindPersistent,
		Nonce: "nonce-dog-new", NewToken: "tok-dog-new",
	})
	if err != nil {
		t.Fatal(err)
	}
	if n, ok := res["name_taken"]; ok {
		t.Errorf("a closed row's name was reported as shared: %v", n)
	}
}
