// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// Enter through Do and the real daemon sweep, never the policy setter alone.
// Replay the actual writer's wire operations at their recorded times.
func TestRetentionInputsThroughProductionWriter(t *testing.T) {
	limits := core.DefaultLimits()
	limits.PostRetention, limits.MaxMailboxDepth, limits.TerminalRetention = 2, 2, 2
	led := &blobDecisionLedger{}
	e := New(core.NewState("retention-writer", limits), led, nil)
	e.SetHumanNotifier(noContactDesktop{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	do := func(op *core.Op) core.Result {
		t.Helper()
		r, err := e.Do(ctx, op)
		if err != nil {
			t.Fatal("writer setup:", op.Kind, err)
		}
		return r
	}
	tokens := map[string]string{}
	for _, name := range []string{"writer", "reader"} {
		tokens[name] = do(&core.Op{Kind: core.OpRegister, Name: name})["token"].(string)
		do(&core.Op{Kind: core.OpAckBoard, Token: tokens[name]})
	}
	if _, err := e.GrantRoleByHuman(ctx, "writer", core.RoleCoordinator); err != nil {
		t.Fatal("setup: grant the isolated fixture writer merge authority:", err)
	}
	for _, space := range []string{"source", "destination"} {
		do(&core.Op{Kind: core.OpSpaceOpen, Token: tokens["writer"], Space: space, Text: space})
		for n := range 3 {
			forged := 999
			op := &core.Op{
				Kind: core.OpSpacePost, Token: tokens["writer"], Space: space, Body: fmt.Sprint(n),
				Retention: &core.RetentionInputs{PostCap: &forged},
			}
			do(op)
			if op.Retention == nil || op.Retention.PostCap == nil || *op.Retention.PostCap != 2 {
				t.Fatal("writer trusted caller policy or omitted its recorded post cap")
			}
		}
	}
	do(&core.Op{Kind: core.OpSpaceMerge, Token: tokens["writer"], Space: "source", To: "destination"})
	for n := range 3 {
		forged := 999
		op := &core.Op{
			Kind: core.OpSendMessage, Token: tokens["writer"], To: "reader", MsgType: core.MsgNotify,
			Body: fmt.Sprint(n), Retention: &core.RetentionInputs{MailboxCap: &forged},
		}
		do(op)
		if op.Retention == nil || op.Retention.MailboxCap == nil || *op.Retention.MailboxCap != 2 {
			t.Fatal("writer trusted caller mailbox policy or omitted the recorded cap")
		}
	}
	if _, err := e.query(ctx, func() core.Result {
		if len(e.state.Spaces["destination"].Posts) != 2 {
			t.Error("setup: post/merge retention did not actually trim")
			return nil
		}
		displaced := 0
		for _, m := range e.state.Messages {
			if m.State == core.MsgStateDisplaced {
				displaced++
			}
		}
		if displaced != 1 {
			t.Error("setup: ordinary writer did not actually displace one FYI", displaced)
			return nil
		}
		// The sweep's ordinary liveness transition makes it a real appended
		// operation even when none of its retention decisions delete anything.
		e.sweep(time.Now().Add(2 * time.Hour))
		marker, first, sweeps := -1, -1, 0
		for i, op := range led.ops {
			if slices.Contains(op.RequiredFeatures, core.FeatureRetentionInputs) {
				marker = i
			}
			if op.Retention != nil && first < 0 {
				first = i
			}
			if op.Kind == core.OpSweep {
				sweeps++
				if op.Retention == nil || op.Retention.Sweep == nil || op.Retention.Sweep.Terminal != 2 {
					t.Error("production sweep omitted the configured retention inputs")
				}
			}
		}
		if marker < 0 || first <= marker || sweeps == 0 {
			t.Error("missing pre-effect fence or real sweep", marker, first, sweeps)
		}
		for _, cap := range []int{1, 128} {
			current := limits
			current.PostRetention, current.MaxMailboxDepth, current.TerminalRetention = cap, cap, cap
			replay := core.NewState("retention-writer", current)
			for i, op := range led.ops {
				raw, err := json.Marshal(op)
				if err != nil {
					t.Error(err)
					return nil
				}
				var decoded core.Op
				if err := json.Unmarshal(raw, &decoded); err != nil {
					t.Error(err)
					return nil
				}
				if _, _, err := replay.Apply(&decoded, led.times[i]); err != nil {
					t.Error("recorded fold:", op.Kind, err)
					return nil
				}
			}
			got, want := *replay, *e.state
			got.Limits, want.Limits = core.Limits{}, core.Limits{}
			a, err := json.Marshal(got)
			if err != nil {
				t.Error(err)
				return nil
			}
			b, err := json.Marshal(want)
			if err != nil {
				t.Error(err)
				return nil
			}
			if string(a) != string(b) {
				t.Errorf("recorded production state changed at current cap %d\ngot %s\nwant %s", cap, a, b)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRecordedRetentionCannotBypassCurrentAdmission(t *testing.T) {
	e, ctx, seed := capacityFixture(t, 1)
	seed(&core.Op{Kind: core.OpSendMessage, Token: "sender-token", To: "reader", MsgType: core.MsgRequest, Body: "already full"})
	// The ordinary first refusal deliberately records a mailbox-full contact.
	// Establish that episode first; this retry must neither bypass capacity
	// nor add a retention marker/message or another contact episode.
	if _, err := e.Do(ctx, &core.Op{
		Kind: core.OpSendMessage, Token: "sender-token", To: "reader",
		MsgType: core.MsgRequest, Body: "establish ordinary full-mailbox episode",
	}); !errors.Is(err, core.ErrMailboxFull) {
		t.Fatal("setup: ordinary full-mailbox refusal:", err)
	}
	var before uint64
	var features []string
	if _, err := e.query(ctx, func() core.Result {
		before, features = e.state.Serial, slices.Clone(e.state.RequiredFeatures)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	forged := 999
	_, err := e.Do(ctx, &core.Op{
		Kind: core.OpSendMessage, Token: "sender-token", To: "reader", MsgType: core.MsgRequest,
		Body: "must refuse", Retention: &core.RetentionInputs{MailboxCap: &forged},
	})
	if !errors.Is(err, core.ErrMailboxFull) {
		t.Fatal("recorded-policy carrier bypassed current admission:", err)
	}
	if _, err := e.query(ctx, func() core.Result {
		if e.state.Serial != before || !slices.Equal(e.state.RequiredFeatures, features) {
			t.Error("refused first send changed state or appended its retention fence")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRetentionFenceIsWrittenOnceAtStartupBeforeFirstRequest(t *testing.T) {
	led := &blobDecisionLedger{}
	start := func(state *core.State) (*Engine, context.Context, func()) {
		t.Helper()
		e := New(state, led, nil)
		e.SetHumanNotifier(noContactDesktop{})
		ctx, cancel := context.WithCancel(context.Background())
		go e.Run(ctx)
		stop := func() { cancel(); <-e.Done() }
		t.Cleanup(stop)
		return e, ctx, stop
	}
	checkFirstRequest := func(e *Engine, ctx context.Context) {
		t.Helper()
		// This query is the FIRST request served by each actual Run loop.
		if _, err := e.query(ctx, func() core.Result {
			markers := 0
			for _, op := range led.ops {
				if slices.Contains(op.RequiredFeatures, core.FeatureRetentionInputs) {
					markers++
					if op.Kind != core.OpRequireV24Features ||
						!slices.Equal(op.RequiredFeatures, []string{core.FeatureFoldInputs, core.FeatureRetentionInputs}) {
						t.Error("retention fence was not a standalone startup record")
					}
				}
			}
			if markers != 1 || !slices.Contains(e.state.RequiredFeatures, core.FeatureRetentionInputs) {
				t.Error("the first served request did not observe exactly one durable retention fence")
			}
			before, records := e.state.Serial, len(led.ops)
			for range 2 {
				e.sweep(time.Now())
			}
			if e.state.Serial != before || len(led.ops) != records {
				t.Error("quiet maintenance inserted a late retention fence after requests were served")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	e, ctx, stop := start(core.NewState("startup-retention", core.DefaultLimits()))
	checkFirstRequest(e, ctx)
	if _, err := e.Do(ctx, &core.Op{Kind: core.OpRegister, Name: "worker"}); err != nil {
		t.Fatal(err)
	}
	stop()
	// Reconstruct from actual serialized writer operations, not an in-memory
	// flag, and restart on the reconstructed board with the same ledger tail.
	replayed := core.NewState("startup-retention", core.DefaultLimits())
	for i, op := range led.ops {
		raw, err := json.Marshal(op)
		if err != nil {
			t.Fatal(err)
		}
		var decoded core.Op
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		if _, _, err := replayed.Apply(&decoded, led.times[i]); err != nil {
			t.Fatal(err)
		}
	}
	e, ctx, stop = start(replayed)
	checkFirstRequest(e, ctx)
	stop()
}
