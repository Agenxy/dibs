// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/procexec"
)

// Optional independent executable proof, in addition to the mandatory current
// reader/writer tests. Build the unmodified pre-retention daemon separately.
func TestRetentionFeatureRefusesActualPredecessor(t *testing.T) {
	old := os.Getenv("DIBS_TEST_RETENTION_OLD_DAEMON")
	if old == "" {
		t.Skip("set DIBS_TEST_RETENTION_OLD_DAEMON to an unmodified pre-retention dibd")
	}
	led, path := newLedger(t)
	dir := filepath.Dir(path)
	for name, body := range map[string]string{"node_id": "test", "local.secret": strings.Repeat("a", 64)} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	limits, _ := retention901Limits("posts")
	state := core.NewState("test", limits)
	retention901History(t, led, state, "posts", false)
	if err := led.Close(); err != nil {
		t.Fatal(err)
	}
	retentionOldReader(t, old, dir, path, false)

	writer, err := Open(path, "test", led.box)
	if err != nil {
		t.Fatal(err)
	}
	state = core.NewState("test", limits)
	if _, err := writer.Replay(state); err != nil || state.Serial != 10 || len(state.Spaces["history"].Posts) != 5 {
		t.Fatal("setup: reopened writer must replay before appending:", err)
	}
	apply(t, state, writer, &core.Op{
		Kind:             core.OpRequireV24Features,
		RequiredFeatures: []string{core.FeatureRetentionInputs},
	}, t0.Add(time.Minute))
	op := &core.Op{Kind: core.OpSpacePost, Token: "writer", Space: "history", Body: "new-format tail"}
	op.Retention = core.PlanRetentionInputs(op, limits)
	if err := state.Admit(op); err != nil {
		t.Fatal(err)
	}
	apply(t, state, writer, op, t0.Add(2*time.Minute))
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	retentionOldReader(t, old, dir, path, true)
	// Actual native compaction must retain the requirement after every
	// feature-bearing operation has left the ledger tail.
	retention901Replay(t, path, limits, true)
	if info, err := os.Stat(path); err != nil || info.Size() != 0 {
		t.Fatal("setup: expected a fully compacted ledger", err)
	}
	retentionOldReader(t, old, dir, path, true)
}

func retentionOldReader(t *testing.T, old, dir, path string, refuse bool) {
	t.Helper()
	actualFeatureReader(t, old, dir, path, core.FeatureRetentionInputs, refuse)
}

func actualFeatureReader(t *testing.T, old, dir, path, feature string, refuse bool) {
	t.Helper()
	before := map[string][]byte{}
	for _, name := range []string{path, filepath.Join(dir, SnapshotName)} {
		raw, err := os.ReadFile(name)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		before[name] = raw
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := procexec.Command(ctx, old, "-dir", dir, "-check", "-addr", "127.0.0.1:4777")
	cmd.WaitDelay = time.Second
	cmd.Env = append(os.Environ(), "DIBS_DIR="+dir, "DIBS_NOTIFY=off", "HOME="+dir,
		"XDG_CONFIG_HOME="+filepath.Join(dir, "config"), "XDG_DATA_HOME="+filepath.Join(dir, "data"))
	out, err := cmd.CombinedOutput()
	if refuse {
		if err == nil || !strings.Contains(string(out), feature) || !strings.Contains(string(out), "upgrade") {
			t.Fatalf("predecessor did not refuse specifically for %s: %v %s", feature, err, out)
		}
	} else if err != nil {
		t.Fatalf("predecessor positive control failed: %v %s", err, out)
	}
	t.Logf("actual predecessor: refuse=%t err=%v output=%s", refuse, err, out)
	for name, original := range before {
		raw, err := os.ReadFile(name)
		if err != nil && !os.IsNotExist(err) || !bytes.Equal(original, raw) {
			t.Fatal("read-only predecessor altered persistence bytes:", err)
		}
	}
}
