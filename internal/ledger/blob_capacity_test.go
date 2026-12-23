// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
)

func TestYoungBlobCapacityDecision(t *testing.T) {
	const count = 200000
	l, path, state := blobSnapshotWithAge(t, count, time.Hour)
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
	payload := make([]byte, state.Limits.MaxBlobSize)
	id := fmt.Sprintf("sha256:%x", sha256.Sum256(payload))
	op := &core.Op{Kind: core.OpPutBlob, Token: "fixture-token", Blob: id, Size: int64(len(payload))}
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
