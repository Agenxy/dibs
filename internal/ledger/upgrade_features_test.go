// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"slices"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestUpgradeReaderFeaturesRespectFencesAfterCompaction(t *testing.T) {
	led, path := newLedger(t)
	state := core.NewState("test", core.DefaultLimits())
	const feature = core.FeatureBlobAdmissionInputs
	if !slices.Contains(led.MissingReaderFeatures(state), feature) {
		t.Fatal("new recorded blob fence was not advertised")
	}
	apply(t, state, led, &core.Op{
		Kind: core.OpRequireV24Features, RequiredFeatures: []string{feature},
	}, t0)
	if err := led.Close(); err != nil {
		t.Fatal(err)
	}
	compacted, err := Open(path, "test", led.box)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = compacted.Close() }()
	compacted.KeepHistory(time.Hour)
	compacted.clock = func() time.Time { return t0.Add(2 * time.Hour) }
	state = core.NewState("test", core.DefaultLimits())
	if _, err := compacted.Replay(state); err != nil {
		t.Fatal(err)
	}
	anchor, ok := compacted.Anchor()
	if !ok || !slices.Contains(anchor.Features, feature) {
		t.Fatal("fixture did not write the fence into the compacted snapshot")
	}
	if slices.Contains(compacted.MissingReaderFeatures(state), feature) {
		t.Fatal("already-fenced board was reported as missing the feature")
	}
}
