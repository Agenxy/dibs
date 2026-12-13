// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// The reproduction is request 722131, from a live board on 2026-12-13.
//
// The author of PR #794 declared "waiting on review" with refs [pr:794]. The
// reviewer's own slot named pr:794 with activity review, and the reviewer was
// a member of several spaces about other work entirely. Dibs then joined the
// author to every one of those spaces, called each "the same work item", and
// warned that it was "about to duplicate" the reviewer's work. Two defects:
//
//   - a ref the reviewer declared pulled the author into spaces whose topic
//     and id do not carry that ref, because a space's refs were read as the
//     union of whatever its members currently declare; and
//   - an author waiting on a reviewer is the process working, not duplication.
//
// Both are entered through DoMatched, the door declare uses in production.
func TestASharedRefDoesNotPullAnAuthorIntoItsReviewersOtherSpaces(t *testing.T) {
	st := core.NewState("test", core.DefaultLimits())
	e := New(st, &memLedger{}, deadProber{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go e.Run(ctx)

	repo := t.TempDir()
	e.SetIndex(repo, cloneScorer{"t", "internal/engine/match.go"}, MatchConfig{Deadline: time.Second},
		IndexInfo{Fingerprint: "h", Identity: core.AgentInfo{RepoRemote: "github.com/acme/dibs"}})
	reg := func(name string) string {
		res, err := e.Do(ctx, &core.Op{Kind: core.OpRegister, Name: name, Agent: &core.AgentInfo{CWD: repo, RepoRemote: "github.com/acme/dibs", RepoRoots: "r1"}})
		if err != nil {
			t.Fatalf("setup: register %s: %v", name, err)
		}
		tok, _ := res["token"].(string)
		if _, err := e.Do(ctx, &core.Op{Kind: core.OpAckBoard, Token: tok}); err != nil {
			t.Fatalf("setup: ack %s: %v", name, err)
		}
		return tok
	}
	reviewer, author, peer := reg("reviewer"), reg("author"), reg("peer")

	// The reviewer's standing spaces, on other work, and its review slot.
	for _, sp := range []struct{ id, topic string }{
		{"pr-282", "finish reviewed coordination guidance"},
		{"dibs-work-3c000b", "remote invite design and auth surfaces"},
	} {
		if _, err := e.Do(ctx, &core.Op{Kind: core.OpSpaceOpen, Token: reviewer, Space: sp.id, Text: sp.topic}); err != nil {
			t.Fatalf("setup: open %s: %v", sp.id, err)
		}
	}
	if _, err := e.Do(ctx, &core.Op{
		Kind: core.OpSetSlot, Token: reviewer, Text: "reviewing #791, #792, #794",
		Refs: []string{"pr:794", "pr:282"}, Activity: "review",
	}); err != nil {
		t.Fatalf("setup: reviewer declare: %v", err)
	}

	// Control first: the matcher must be able to join on a declared ref here,
	// or the assertions below would pass on a board that joins nothing. A
	// second reviewer naming pr:282 (same role, so not complementary) joins
	// the space that carries it.
	ctl, err := e.DoMatched(ctx, &core.Op{
		Kind: core.OpSetSlot, Token: peer, Text: "second review of the coordination guidance",
		Refs: []string{"pr:282"}, Activity: "review",
	})
	if err != nil {
		t.Fatalf("control declare: %v", err)
	}
	if !joinedTo(ctl, "pr-282") {
		t.Fatalf("control: a declared pr:282 did not join space pr-282; spaces = %v. "+
			"Without this the test below cannot fail", ctl["spaces"])
	}

	res, err := e.DoMatched(ctx, &core.Op{
		Kind: core.OpSetSlot, Token: author, Text: "PR #794 delivered, waiting on review",
		Refs: []string{"pr:794"}, Waiting: "reviewer",
	})
	if err != nil {
		t.Fatalf("author declare: %v", err)
	}
	for _, sp := range []string{"pr-282", "dibs-work-3c000b"} {
		if joinedTo(res, sp) {
			t.Errorf("the author was joined to %s, whose topic is not pr:794: a ref the "+
				"reviewer declared must not carry the author into the reviewer's other work", sp)
		}
	}
	if w, _ := res["warning"].(string); w != "" {
		t.Errorf("author waiting on its reviewer was warned %q: that pair is the process, "+
			"not duplication", w)
	}
}

func joinedTo(res core.Result, space string) bool {
	sug, _ := res["spaces"].([]Suggestion)
	for _, s := range sug {
		if s.Space == space && s.Action == "joined" {
			return true
		}
	}
	return false
}

// The same defect from the other side, reproduced by the reviewer on the live
// board (722305): an IMPLEMENTER declaring pr:794 among other refs was joined
// to a space about the role-split discussion, because one member of that
// space had pr:794 in its slot. Not a reviewer/author pair, so only the
// carried-ref rule can stop it.
func TestASharedRefDoesNotPullAnImplementerIntoASpaceAboutOtherWork(t *testing.T) {
	st := core.NewState("test", core.DefaultLimits())
	e := New(st, &memLedger{}, deadProber{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go e.Run(ctx)

	repo := t.TempDir()
	e.SetIndex(repo, cloneScorer{"t", "internal/engine/match.go"}, MatchConfig{Deadline: time.Second},
		IndexInfo{Fingerprint: "h", Identity: core.AgentInfo{RepoRemote: "github.com/acme/dibs"}})
	reg := func(name string) string {
		res, err := e.Do(ctx, &core.Op{
			Kind: core.OpRegister, Name: name,
			Agent: &core.AgentInfo{CWD: repo, RepoRemote: "github.com/acme/dibs", RepoRoots: "r1"},
		})
		if err != nil {
			t.Fatalf("setup: register %s: %v", name, err)
		}
		tok, _ := res["token"].(string)
		if _, err := e.Do(ctx, &core.Op{Kind: core.OpAckBoard, Token: tok}); err != nil {
			t.Fatalf("setup: ack %s: %v", name, err)
		}
		return tok
	}
	member, implementer := reg("member"), reg("implementer")
	if _, err := e.Do(ctx, &core.Op{
		Kind: core.OpSpaceOpen, Token: member,
		Space: "dibs-work-973b5e", Text: "role split between reviewer and author",
	}); err != nil {
		t.Fatalf("setup: open: %v", err)
	}
	if _, err := e.Do(ctx, &core.Op{
		Kind: core.OpSetSlot, Token: member,
		Text: "pr 794 delivered", Refs: []string{"pr:794"}, Activity: "implement",
	}); err != nil {
		t.Fatalf("setup: member declare: %v", err)
	}
	res, err := e.DoMatched(ctx, &core.Op{
		Kind: core.OpSetSlot, Token: implementer,
		Text: "implementing matching fixes", Refs: []string{"pr:796", "pr:793", "pr:794"}, Activity: "implement",
	})
	if err != nil {
		t.Fatalf("declare: %v", err)
	}
	if joinedTo(res, "dibs-work-973b5e") {
		t.Errorf("implementer joined dibs-work-973b5e, whose topic carries none of its refs")
	}
	// The overlap with the member is still REPORTED: this narrows joins, it
	// does not hide that two agents named the same PR.
	if ov, _ := res["overlaps"].([]core.SlotOverlap); len(ov) == 0 {
		t.Errorf("the shared pr:794 is no longer reported at all; want it in overlaps, got %v", res["overlaps"])
	}
}

// The suggest-only hint said "never joined automatically" while the default
// policy joined on declared refs (722131): a sentence describing a rule that
// lives somewhere else, with nothing tying the two. This ties them. It asks
// the join decision itself, under a zero threshold, what it does with a
// scored match and with a declared ref the space carries, and requires the
// hint to say the same. Change either rule without the other and this fails.
func TestTheSuggestOnlyHintSaysWhatTheJoinPathDoes(t *testing.T) {
	hint := matchHint(MatchStatus{Phase: MatchNoThreshold})
	scored := core.AgentMatch{Relation: core.RelationPossible, Score: 0.9}
	declared := core.AgentMatch{Relation: core.RelationSameItem, SharedIDs: []string{"pr:1"}}
	cfg := MatchConfig{} // the default policy, JoinThreshold 0: suggest-only
	if shouldAutoJoin(cfg, scored) && cfg.JoinThreshold > 0 {
		t.Fatal("setup: a scored match joined with no threshold set")
	}
	if !strings.Contains(hint, "scored matches are suggested") {
		t.Errorf("hint %q does not say scored matches are only suggested", hint)
	}
	joinsDeclared := shouldAutoJoin(cfg, declared) && len(declared.SharedIDs) > 0
	saysJoins := strings.Contains(hint, "joins the space that names it")
	if joinsDeclared != saysJoins {
		t.Errorf("join path joins a declared ref: %v; hint says it does: %v (%q)",
			joinsDeclared, saysJoins, hint)
	}
	if strings.Contains(hint, "never joined") {
		t.Errorf("hint %q claims nothing is joined", hint)
	}
	if !strings.Contains(hint, AutoJoinNever) || shouldAutoJoin(MatchConfig{AutoJoin: AutoJoinNever}, declared) {
		t.Errorf("hint must name the auto_join = %q exception, and that setting must stop the join", AutoJoinNever)
	}
}
