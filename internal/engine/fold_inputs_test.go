// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// Real ingress, actual append receipts and serialized ops: a setter-only test
// would also pass if prepareAppend never called the planner.
func TestFoldInputsThroughProductionWriter(t *testing.T) {
	limits := core.DefaultLimits()
	limits.DefaultDeadline, limits.MaxDeadline, limits.MaxDeadlineDormant = 10*time.Minute, time.Hour, 48*time.Hour
	limits.AgentTTL = 10 * time.Minute
	led := &blobDecisionLedger{}
	e := New(core.NewState("fold-writer", limits), led, nil)
	e.SetHumanNotifier(noContactDesktop{})
	ctx, cancel := context.WithCancel(t.Context())
	go e.Run(ctx)
	t.Cleanup(func() { cancel(); <-e.Done() })
	do := func(op *core.Op) core.Result {
		t.Helper()
		result, err := e.Do(ctx, op)
		if err != nil {
			t.Fatal("writer setup:", op.Kind, err)
		}
		want := core.PlanFoldInputs(op, limits)
		if !reflect.DeepEqual(op.Fold, want) {
			t.Fatal("production writer omitted or trusted caller policy:", op.Kind, op.Fold, want)
		}
		return result
	}
	tokens := map[string]string{}
	for _, name := range []string{"writer", "reader", "persistent"} {
		forged := time.Nanosecond
		op := &core.Op{Kind: core.OpRegister, Name: name, Fold: &core.FoldInputs{RegisterTTL: &forged}}
		if name == "persistent" {
			op.AgentKind, op.Nonce = core.KindPersistent, "persistent-held-nonce"
		}
		tokens[name] = do(op)["token"].(string)
		do(&core.Op{Kind: core.OpAckBoard, Token: tokens[name]})
	}
	for _, scenario := range []struct {
		to       string
		seconds  int
		deferred bool
	}{
		{"reader", 0, false},
		{"reader", 1 << 30, false},
		{"persistent", 1 << 30, false},
		{"reader", 0, true},
		{"persistent", 1 << 30, true},
	} {
		do(&core.Op{
			Kind: core.OpSendMessage, Token: tokens["writer"], To: scenario.to,
			MsgType: core.MsgQuestion, Body: "recorded response clock", DeadlineSec: scenario.seconds,
			DeliveryStart: scenario.deferred, Fold: &core.FoldInputs{Send: &core.SendFoldInputs{}},
		})
	}
	if _, err := e.query(ctx, func() core.Result {
		featureAt, firstInput := -1, -1
		for i, op := range led.ops {
			if slices.Contains(op.RequiredFeatures, core.FeatureFoldInputs) {
				if featureAt != -1 {
					t.Error("writer appended a duplicate fold requirement")
				}
				featureAt = i
			}
			if op.Fold != nil && firstInput == -1 {
				firstInput = i
			}
		}
		if featureAt < 0 || firstInput <= featureAt {
			t.Error("missing pre-effect reader fence", featureAt, firstInput)
		}
		for _, scale := range []time.Duration{time.Second, 96 * time.Hour} {
			current := limits
			current.DefaultDeadline, current.MaxDeadline, current.MaxDeadlineDormant, current.AgentTTL = scale, scale, scale, scale
			replayed := core.NewState("fold-writer", current)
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
				if _, _, err := replayed.Apply(&decoded, led.times[i]); err != nil {
					t.Error("actual writer replay:", decoded.Kind, err)
					return nil
				}
			}
			left, right := *replayed, *e.state
			left.Limits, right.Limits = core.Limits{}, core.Limits{}
			a, err := json.Marshal(left)
			if err != nil {
				t.Error(err)
			}
			b, err := json.Marshal(right)
			if err != nil {
				t.Error(err)
			}
			if string(a) != string(b) || replayed.Limits != current {
				t.Errorf("writer's complete wire fold changed under current policy %s\ngot %s\nwant %s", scale, a, b)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
