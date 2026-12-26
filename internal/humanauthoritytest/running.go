// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package humanauthoritytest

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/ledger"
)

// Start runs a fixture over a fresh real ledger and joins it before closing
// that ledger. The caller isolates HOME/app paths before starting the engine.
func Start(t *testing.T, policy core.HumanAuthorityPolicy) *engine.Engine {
	t.Helper()
	dir := t.TempDir()
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	led, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"), "authority-fixture", box)
	if err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(core.NewState("authority-fixture", core.DefaultLimits()), led, nil, policy)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		eng.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		if err := led.Close(); err != nil {
			t.Errorf("close fixture ledger: %v", err)
		}
	})
	return eng
}
