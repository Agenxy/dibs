// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
)

const (
	blobDecisionBoard          = "blob-input-bound"
	blobDecisionScale          = 200_000
	blobDecisionSnapshotSample = 256
)

// At 200,000 expired blobs, the real writer must record a bounded decision
// that Verify can read and low-limit Replay can reproduce. The same checks
// run on a 256-blob production encrypted snapshot. The codec operates on
// serialized state bytes, so that case exercises sealing, opening and the
// snapshot anchor.
func TestLargeBlobDecisionStaysReadable(t *testing.T) {
	t.Run("scale", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { checkLargeBlobDecision(t, blobDecisionScale, false) })
	})
	t.Run("encrypted_snapshot", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { checkLargeBlobDecision(t, blobDecisionSnapshotSample, true) })
	})
}

func checkLargeBlobDecision(t *testing.T, count int, sealedSnapshot bool) {
	// Keep the expired victims available until the writer handles put_blob.
	// The fixture uses real disk I/O even under synctest.
	const age = 8 * 24 * time.Hour
	now := time.Now().UTC()
	l, path, state := openBlobDecisionFixture(t, count, now, age, sealedSnapshot)
	e := engine.New(state, l, nil)
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan any, 1)
	go func() { defer func() { failure := recover(); cancel(); finished <- failure }(); e.Run(ctx) }()
	joined := false
	t.Cleanup(func() {
		cancel()
		if !joined {
			<-finished
		}
	})
	op := maximumBlobFixtureUpload(state)
	id := op.Blob
	if _, err := e.Do(ctx, op); err != nil {
		t.Fatal("production writer refused a fitting item", err)
	}
	cancel()
	failure := <-finished
	joined = true
	if failure != nil {
		t.Fatal("writer panicked", failure)
	}
	if len(state.Blobs) != 1 || state.Blobs[id] == nil {
		t.Fatal("writer did not actually remove the historical registry")
	}
	encoded, err := json.Marshal(op)
	if err != nil || len(encoded) >= 4096 {
		t.Fatalf("decision metadata grew with victim count: bytes=%d error=%v", len(encoded), err)
	}
	if _, _, err := Verify(path); err != nil {
		t.Fatal("acknowledged ledger is unreadable", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte{'\n'}) {
		var row Line
		if err := json.Unmarshal(line, &row); err != nil {
			t.Fatal(err)
		}
		if row.Op == nil || row.Op.Kind == core.OpSweep {
			t.Fatal("fixture was cleared by a sweep instead of the upload decision")
		}
	}
	box, err := LoadKey(filepath.Join(filepath.Dir(path), "key"))
	if err != nil {
		t.Fatal(err)
	}
	reader, err := OpenReadOnly(path, blobDecisionBoard, box)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	low := core.DefaultLimits()
	low.MaxBlobSize, low.PerAgentBlobBytes, low.BlobStoreBytes = 1, 1, 1
	replayed := core.NewState(blobDecisionBoard, low)
	if !sealedSnapshot {
		// Reconstruct the writer's full prestate independently so the fold
		// has every victim and observes the reader's own lower limits.
		replayed = blobDecisionPrestate(t, count, now, age)
		replayed.Limits = low
	}
	if _, err := reader.Replay(replayed); err != nil {
		t.Fatal("recorded inputs failed lower-limit replay", err)
	}
	if state.Serial != replayed.Serial || !sameState(reflect.ValueOf(state.Blobs), reflect.ValueOf(replayed.Blobs)) {
		t.Fatal("recorded inputs changed the eviction fold on replay")
	}
	t.Logf("victims=%d decision_bytes=%d ledger_bytes=%d replay_serial=%d", count, len(encoded), len(raw), replayed.Serial)
}

// The ledger sees only the upload's declared size and content address. Reuse
// the digest of the original 64 MiB zero fixture without hashing its bytes
// on every run. Each upload still declares the board's full size limit.
func maximumBlobFixtureUpload(state *core.State) *core.Op {
	return &core.Op{
		Kind: core.OpPutBlob, Token: "fixture-token", Size: int64(state.Limits.MaxBlobSize),
		Blob: "sha256:3b6a07d0d404fab4e23b6d34bc6696a6a312dd92821332385e5af7c01c421351",
	}
}

func blobDecisionPrestate(t *testing.T, count int, now time.Time, age time.Duration) *core.State {
	t.Helper()
	limits := core.DefaultLimits()
	limits.BlobStoreBytes = limits.MaxBlobSize
	created := now.Add(-age)
	s := core.NewState(blobDecisionBoard, limits)
	_, _, err := s.Apply(&core.Op{
		Kind: core.OpRegister, Name: "owner", AgentKind: core.KindPersistent,
		Nonce: "private-bound-fixture-nonce", NewToken: "fixture-token",
	}, created)
	if err != nil {
		t.Fatal(err)
	}
	s.Blobs = make(map[string]*core.Blob, count)
	var address [len("sha256:") + sha256.Size*2]byte
	copy(address[:], "sha256:")
	for i := range count {
		sum := sha256.Sum256([]byte{byte(i >> 16), byte(i >> 8), byte(i)})
		hex.Encode(address[len("sha256:"):], sum[:])
		id := string(address[:])
		if s.Blobs[id] != nil {
			t.Fatal("fixture unexpectedly deduplicated content")
		}
		s.Blobs[id] = &core.Blob{
			ID: id, Size: 3, CreatedSerial: uint64(i + 2), CreatedAt: created,
			Owners: map[string]bool{"owner": true},
		}
	}
	s.Serial = uint64(count + 1)
	// A recent durable checkpoint prevents boot's stale-agent sweep from
	// clearing this precondition before the tested production put can run.
	if _, _, err := s.Apply(&core.Op{Kind: core.OpAckBoard, Token: "fixture-token"}, now); err != nil {
		t.Fatal(err)
	}
	return s
}

func openBlobDecisionFixture(
	t *testing.T, count int, now time.Time, age time.Duration, sealedSnapshot bool,
) (*Ledger, string, *core.State) {
	t.Helper()
	dir := t.TempDir()
	box, err := LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	loaded := blobDecisionPrestate(t, count, now, age)
	if sealedSnapshot {
		header := SnapshotHeader{Node: loaded.NodeID, Serial: loaded.Serial, Created: now}
		if err := writeSnapshot(filepath.Join(dir, SnapshotName), header, loaded, box); err != nil {
			t.Fatal(err)
		}
		loaded = core.NewState(blobDecisionBoard, loaded.Limits)
	}
	path := filepath.Join(dir, "ledger.jsonl")
	l, err := Open(path, blobDecisionBoard, box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	if _, err := l.Replay(loaded); err != nil || len(loaded.Blobs) != count {
		t.Fatalf("fixture replay left %d of %d blobs: %v", len(loaded.Blobs), count, err)
	}
	return l, path, loaded
}
