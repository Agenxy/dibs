// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func assertCanonicalPreviewMarkerBeforeSend(t *testing.T, e *Engine, ctx context.Context, led *memLedger) {
	t.Helper()
	if _, err := e.query(ctx, func() core.Result {
		marker, send, count := -1, -1, 0
		for i, op := range led.ops {
			if slices.Contains(op.RequiredFeatures, core.FeatureCanonicalPreviewCollections) {
				marker, count = i, count+1
				if op.Kind != core.OpRequireV24Features || !slices.Equal(op.RequiredFeatures, []string{core.FeatureCanonicalPreviewCollections}) {
					t.Error("canonical format marker is not its exact additive v24 requirement")
				}
			}
			if op.Kind == core.OpSendMessage && op.Recovery != nil {
				send = i
				if !strings.HasPrefix(op.Recovery.Fence, "v4:sha256:") || !op.UsesCanonicalPreview() {
					t.Error("fresh production recovery send did not record the canonical v4 format")
				}
			}
		}
		if count != 1 || marker < 0 || send < 0 || marker >= send {
			t.Errorf("canonical requirement must be recorded once BEFORE the new-format effect: count=%d marker=%d send=%d", count, marker, send)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBootFencesCanonicalPreviewWithoutActiveAgentsBeforeServing(t *testing.T) {
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "USERPROFILE"} {
		t.Setenv(key, t.TempDir())
	}
	for _, kind := range []string{"merge", "recovery"} {
		t.Run(kind, func(t *testing.T) {
			state := core.NewState("canonical-boot", core.DefaultLimits())
			state.Serial = 1
			message := &core.Message{
				Serial: 1, From: "retired", To: "gone", Type: core.MsgRequest,
				State: core.MsgStatePending, SentAt: time.Now(), Deadline: time.Now().Add(time.Hour),
			}
			if kind == "merge" {
				message.Merge = &core.MergeRequest{
					From: "old", Into: "new",
					Fence: "merge:v3:sha256:" + strings.Repeat("a", 64) + "/" + strings.Repeat("b", 320),
				}
			} else {
				message.Recovery = &core.RecoveryRequest{From: "old", Into: "new", Fence: "v4:sha256:" + strings.Repeat("a", 64)}
			}
			state.Messages[1] = message
			led := &memLedger{}
			e, ctx := runContactReplayEngine(t, state, led, nil)
			if _, err := e.query(ctx, func() core.Result {
				if len(e.state.Agents) != 0 || !slices.Contains(e.state.RequiredFeatures, core.FeatureCanonicalPreviewCollections) {
					t.Error("boot did not fence retained new-format mail on an empty board")
				}
				markers := 0
				for _, op := range led.ops {
					if slices.Contains(op.RequiredFeatures, core.FeatureCanonicalPreviewCollections) {
						markers++
						if op.Kind != core.OpRequireV24Features {
							t.Error("boot selected the wrong reader generation")
						}
					}
				}
				if markers != 1 {
					t.Error("boot must append exactly one canonical requirement", markers)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
