// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
)

// At 200,000 young blobs, the production writer must reclaim capacity within
// the time bound and leave a compact, readable decision. The timer starts
// after loading the state, so a 256-blob case separately exercises opening
// the encrypted snapshot and putting after restore.
func TestYoungBlobCapacityDecision(t *testing.T) {
	t.Run("scale", func(t *testing.T) {
		checkYoungBlobCapacityDecision(t, blobDecisionScale, false)
	})
	t.Run("encrypted_snapshot", func(t *testing.T) {
		checkYoungBlobCapacityDecision(t, blobDecisionSnapshotSample, true)
	})
}

func checkYoungBlobCapacityDecision(t *testing.T, count int, sealedSnapshot bool) {
	l, path, state := openBlobDecisionFixture(t, count, time.Now().UTC(), time.Hour, sealedSnapshot)
	e := engine.New(state, l, nil)
	ctx, cancel := context.WithCancel(t.Context())
	go e.Run(ctx)
	t.Cleanup(func() {
		cancel()
		<-e.Done()
	})
	// Wait for the writer to start before timing the upload. These victims
	// are newer than the retention limits and past the upload grace window.
	if _, err := e.Do(ctx, &core.Op{Kind: core.OpAckBoard, Token: "fixture-token"}); err != nil {
		t.Fatal(err)
	}
	op := maximumBlobFixtureUpload(state)
	id := op.Blob
	started := time.Now()
	if _, err := e.Do(ctx, op); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(started)
	cancel()
	<-e.Done()
	if len(state.Blobs) != 1 || state.Blobs[id] == nil || op.BlobAdmission == nil {
		t.Fatal("the upload did not evict the capacity fixture")
	}
	if elapsed > 30*time.Second {
		t.Errorf("capacity eviction of %d young blobs took %s, want at most 30s", count, elapsed)
	}
	encoded, err := json.Marshal(op)
	if err != nil || len(encoded) >= 4096 {
		t.Fatalf("capacity decision metadata grew with victim count: bytes=%d error=%v", len(encoded), err)
	}
	if _, _, err := Verify(path); err != nil {
		t.Fatal("acknowledged capacity decision made the ledger unreadable", err)
	}
	t.Logf("victims=%d decision_bytes=%d writer_time=%s", count, len(encoded), elapsed)
}
