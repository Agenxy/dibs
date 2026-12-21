// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
)

func TestCapturePinsSnapshotAndRefusesReplacedLedger(t *testing.T) {
	dir := t.TempDir()
	const node = "fixture"
	for name, contents := range map[string]string{"node_id": node, "local.secret": "fixture-only"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, ledgerName)
	led, err := ledger.Open(file, node, box)
	if err != nil {
		t.Fatal(err)
	}
	limits := core.DefaultLimits()
	state := core.NewState(node, limits)
	op := &core.Op{Kind: core.OpRegister, Name: "worker", NewToken: "private-test-token"}
	at := time.Now().Add(-2 * time.Hour)
	if _, _, err := state.Apply(op, at); err != nil {
		t.Fatal(err)
	}
	if err := led.Append(state.Serial, at, op); err != nil {
		t.Fatal(err)
	}
	led.KeepHistory(time.Hour)
	state = core.NewState(node, limits)
	if _, err := led.Replay(state); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = led.Close() }()
	if _, ok := led.Anchor(); !ok {
		t.Fatal("fixture did not reach a compacted board")
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	cut := new(Capture)
	defer cut.Close()
	if err := cut.Open(root, led, node, state.Serial, limits, nil); err != nil {
		t.Fatal(err)
	}
	if err := cut.Stage(t.Context(), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(file, file+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cut.CheckGeneration(); err == nil {
		t.Fatal("a capture survived replacement of its ledger")
	}
}
