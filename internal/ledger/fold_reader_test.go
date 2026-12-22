// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// A #908-only daemon knows retention inputs but not the new non-drop carrier.
// Test that real executable, not this package's idea of an older feature list.
func TestFoldFeatureRefusesActualRetentionOnlyPredecessor(t *testing.T) {
	old := os.Getenv("DIBS_TEST_FOLD_OLD_DAEMON")
	if old == "" {
		t.Skip("set DIBS_TEST_FOLD_OLD_DAEMON to the independently built #908 daemon")
	}
	led, path := newLedger(t)
	dir := filepath.Dir(path)
	for name, body := range map[string]string{"node_id": "test", "local.secret": strings.Repeat("a", 64)} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	limits := core.DefaultLimits()
	state := core.NewState("test", limits)
	apply(t, state, led, &core.Op{Kind: core.OpRequireV24Features, RequiredFeatures: []string{core.FeatureRetentionInputs}}, t0)
	apply(t, state, led, &core.Op{Kind: core.OpRegister, Name: "worker", NewToken: "worker"}, t0)
	apply(t, state, led, &core.Op{Kind: core.OpAckBoard, Token: "worker"}, t0)
	if err := led.Close(); err != nil {
		t.Fatal(err)
	}
	actualFeatureReader(t, old, dir, path, core.FeatureFoldInputs, false)
	writer, err := Open(path, "test", led.box)
	if err != nil {
		t.Fatal(err)
	}
	state = core.NewState("test", limits)
	if _, err := writer.Replay(state); err != nil || state.Serial != 3 || state.Agents["worker"] == nil {
		t.Fatal("setup: replay the old accepted prefix before appending:", err)
	}
	apply(t, state, writer, &core.Op{
		Kind:             core.OpRequireV24Features,
		RequiredFeatures: []string{core.FeatureFoldInputs},
	}, t0.Add(time.Minute))
	op := &core.Op{Kind: core.OpSendMessage, Token: "worker", To: "worker", MsgType: core.MsgQuestion, Body: "new clock"}
	op.Fold = core.PlanFoldInputs(op, limits)
	if err := state.Admit(op); err != nil {
		t.Fatal(err)
	}
	apply(t, state, writer, op, t0.Add(2*time.Minute))
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	actualFeatureReader(t, old, dir, path, core.FeatureFoldInputs, true)
	retention901Replay(t, path, limits, true)
	if info, err := os.Stat(path); err != nil || info.Size() != 0 {
		t.Fatal("setup: old-reader snapshot proof requires the complete tail compacted", err)
	}
	actualFeatureReader(t, old, dir, path, core.FeatureFoldInputs, true)
}
