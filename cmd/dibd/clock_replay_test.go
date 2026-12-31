// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
)

func TestConservativeHistoryCompactionUsesDurableHorizon(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ledger.jsonl")
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	log, err := ledger.Open(path, "time-fixture", box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	latest := time.Date(2023, 10, 8, 11, 0, 0, 0, time.UTC)
	for i, date := range []time.Time{latest.Add(-30 * time.Hour), latest.Add(-time.Minute), latest} {
		op := &core.Op{Kind: core.OpRegister, Name: []string{"alice", "bob", "carol"}[i]}
		if err := log.Append(uint64(i+1), date, op); err != nil {
			t.Fatal(err)
		}
	}

	st := core.NewState("time-fixture", core.DefaultLimits())
	if err := prepareConservativeHistory(log, st, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if st.Serial != 0 {
		t.Fatal("the conservative lookahead populated the serving fold")
	}
	if n, err := log.Replay(st); err != nil || n != 3 || st.Serial != 3 {
		t.Fatalf("compacted replay lost state: n=%d, serial=%d, error=%v", n, st.Serial, err)
	}
	if h, present := log.Anchor(); !present || h.Serial != 1 {
		t.Fatalf("only the first record is older than the verified horizon: %+v", h)
	}
}
