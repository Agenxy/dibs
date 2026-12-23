// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/gob"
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

// The original RED witness: 200000 victims made a 19000837-byte acknowledged
// ledger which Verify refused. Keep the scale and the production writer door.
func TestLargeBlobDecisionStaysReadable(t *testing.T) {
	// Keep the expired victims available until the production writer handles
	// put_blob. The fixture uses real disk I/O, so wall-clock time can pass
	// during setup or admission without making the sweep run ahead of it.
	synctest.Test(t, checkLargeBlobDecision)
}

func checkLargeBlobDecision(t *testing.T) {
	const count = 200000
	l, path, state := largeBlobSnapshot(t, count)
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
	reader, err := OpenReadOnly(path, "blob-input-bound", box)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	low := core.DefaultLimits()
	low.MaxBlobSize, low.PerAgentBlobBytes, low.BlobStoreBytes = 1, 1, 1
	replayed := core.NewState("blob-input-bound", low)
	if _, err := reader.Replay(replayed); err != nil {
		t.Fatal("recorded inputs failed lower-limit replay", err)
	}
	if state.Serial != replayed.Serial || !sameState(reflect.ValueOf(state.Blobs), reflect.ValueOf(replayed.Blobs)) {
		t.Fatal("recorded inputs changed the eviction fold on replay")
	}
	t.Logf("victims=%d decision_bytes=%d ledger_bytes=%d replay_serial=%d", count, len(encoded), len(raw), replayed.Serial)
}

func largeBlobSnapshot(t *testing.T, count int) (*Ledger, string, *core.State) {
	t.Helper()
	return blobSnapshotWithAge(t, count, 8*24*time.Hour)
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

func blobSnapshotWithAge(t *testing.T, count int, age time.Duration) (*Ledger, string, *core.State) {
	t.Helper()
	dir := t.TempDir()
	box, err := LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	limits := core.DefaultLimits()
	limits.BlobStoreBytes = limits.MaxBlobSize
	now := time.Now().UTC()
	created := now.Add(-age)
	s := core.NewState("blob-input-bound", limits)
	_, _, err = s.Apply(&core.Op{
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
	writeBlobFixtureSnapshot(t, filepath.Join(dir, SnapshotName), s, box, now)
	path := filepath.Join(dir, "ledger.jsonl")
	l, err := Open(path, s.NodeID, box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	loaded := core.NewState(s.NodeID, limits)
	if _, err := l.Replay(loaded); err != nil || len(loaded.Blobs) != count {
		t.Fatal("snapshot fixture did not load its complete registry", err)
	}
	return l, path, loaded
}

// This fixture starts at an already compacted board. Write the real encrypted
// snapshot format once. Production Replay checks the registry before the
// writer acts on it.
func writeBlobFixtureSnapshot(t *testing.T, path string, s *core.State, box *Box, now time.Time) {
	t.Helper()
	header := snapshotHeaderForState(SnapshotHeader{Node: s.NodeID, Serial: s.Serial, Created: now}, s)
	raw, err := json.Marshal(header)
	if err != nil {
		t.Fatal(err)
	}
	var encoded bytes.Buffer
	if err := gob.NewEncoder(&encoded).Encode(s); err != nil {
		t.Fatal(err)
	}
	sealed, err := box.SealBytes(encoded.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(append(raw, '\n'), sealed...), 0o600); err != nil {
		t.Fatal(err)
	}
}
