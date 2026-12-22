// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

type blobDecisionLedger struct {
	memLedger
	times []time.Time
}

func (l *blobDecisionLedger) Append(serial uint64, now time.Time, op *core.Op) error {
	l.times = append(l.times, now)
	return l.memLedger.Append(serial, now, op)
}

func TestBlobWriterRecordsReplayDecisions(t *testing.T) {
	for _, direct := range []bool{false, true} {
		t.Run(map[bool]string{false: "upload", true: "direct"}[direct], func(t *testing.T) {
			limits := core.DefaultLimits()
			limits.MaxBlobSize, limits.BlobStoreBytes, limits.PerAgentBlobBytes = 8, 12, 24
			led := &blobDecisionLedger{}
			e := New(core.NewState("blob-replay", limits), led, nil)
			e.SetBlobs(newMemBlobs())
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { e.Run(ctx); close(done) }()
			t.Cleanup(func() { cancel(); <-done })
			r, err := e.Do(ctx, &core.Op{Kind: core.OpRegister, Name: "worker"})
			if err != nil {
				t.Fatal(err)
			}
			for _, payload := range []string{"first123", "second45"} {
				if direct {
					_, err = e.Do(ctx, &core.Op{Kind: core.OpPutBlob, Token: r["token"].(string), Blob: "sha256:" + hashHex([]byte(payload)), Size: 8})
				} else {
					_, err = e.PutBlob(ctx, r["token"].(string), []byte(payload), "", "")
				}
				if err != nil {
					t.Fatalf("production writer setup: %v", err)
				}
			}
			_, err = e.query(ctx, func() core.Result {
				// Exercise wire decoding too: Token is deliberately not ledgered.
				lowered := limits
				lowered.MaxBlobSize, lowered.BlobStoreBytes, lowered.PerAgentBlobBytes = 1, 1, 1
				replay := core.NewState("blob-replay", lowered)
				marker, firstPut, puts := -1, -1, 0
				for i, op := range led.ops {
					if op.Kind == core.OpRequireV24Features && slices.Contains(op.RequiredFeatures, core.FeatureBlobAdmissionInputs) {
						if marker != -1 {
							t.Error("blob requirement marker repeated")
						}
						marker = i
					}
					if op.Kind == core.OpPutBlob {
						puts++
						if firstPut < 0 {
							firstPut = i
						}
						if op.BlobAdmission == nil || op.BlobAdmission.StoreBytes != 12 {
							t.Error("writer omitted bounded effective inputs or recorded an unbounded victim list")
						}
					}
					data, marshalErr := json.Marshal(op)
					if marshalErr != nil {
						return core.Result{"error": marshalErr}
					}
					var decoded core.Op
					if decodeErr := json.Unmarshal(data, &decoded); decodeErr != nil {
						return core.Result{"error": decodeErr}
					}
					if _, _, applyErr := replay.Apply(&decoded, led.times[i]); applyErr != nil {
						t.Errorf("accepted %s rejected under lower limits: %v", op.Kind, applyErr)
						return nil
					}
				}
				if puts != 2 || marker < 0 || marker >= firstPut {
					t.Errorf("reader fence must precede the first blob append: marker=%d put=%d count=%d", marker, firstPut, puts)
				}
				if !reflect.DeepEqual(replay.Blobs, e.state.Blobs) {
					t.Errorf("lower limits changed recorded registry: got %+v want %+v", replay.Blobs, e.state.Blobs)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestFailedBlobAdmissionDoesNotEvict(t *testing.T) {
	e, token, ctx := transferEngineFixture(t, newMemBlobs())
	stored, err := e.PutBlob(ctx, token, []byte("12345678"), "", "")
	if err != nil {
		t.Fatal(err)
	}
	var before uint64
	if _, err := e.query(ctx, func() core.Result {
		e.state.Limits.MaxBlobSize, e.state.Limits.PerAgentBlobBytes = 16, 32
		before = e.state.Serial
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, err = e.Do(ctx, &core.Op{Kind: core.OpPutBlob, Token: token, Blob: "sha256:" + hashHex([]byte("123456789")), Size: 9})
	if !errors.Is(err, core.ErrStoreFull) {
		t.Fatalf("expected capacity refusal: %v", err)
	}
	if _, err := e.query(ctx, func() core.Result {
		if e.state.Serial != before || e.state.Blobs[stored["blob"].(string)] == nil {
			t.Error("failed admission changed registry or serial")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBlobWriterReplacesCallerSuppliedPolicy(t *testing.T) {
	e, token, ctx := transferEngineFixture(t, newMemBlobs())
	stored, err := e.PutBlob(ctx, token, []byte("12345678"), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.query(ctx, func() core.Result {
		e.state.Limits.BlobStoreBytes, e.state.Limits.PerAgentBlobBytes = 16, 16
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	op := &core.Op{
		Kind: core.OpPutBlob, Token: token, Blob: "sha256:" + hashHex([]byte("other123")), Size: 8,
		BlobAdmission: &core.BlobAdmission{
			StoreBytes: 8, MaxBlobSize: 8, PerAgentBytes: 16,
			EvaluatedAt: time.Now().Add(24 * time.Hour),
		},
	}
	if _, err := e.Do(ctx, op); err != nil {
		t.Fatal(err)
	}
	if _, err := e.query(ctx, func() core.Result {
		if len(e.state.Blobs) != 2 || e.state.Blobs[stored["blob"].(string)] == nil || op.BlobAdmission.StoreBytes != 16 {
			t.Error("caller's forged decision replaced writer admission")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFirstRefusedBlobDoesNotAppendReaderMarker(t *testing.T) {
	led := &memLedger{}
	limits := core.DefaultLimits()
	limits.MaxBlobSize, limits.BlobStoreBytes, limits.PerAgentBlobBytes = 16, 8, 32
	e, ctx := runContactReplayEngine(t, core.NewState("refused-blob-fence", limits), led, nil)
	r, err := e.Do(ctx, &core.Op{Kind: core.OpRegister, Name: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.Do(ctx, &core.Op{Kind: core.OpPutBlob, Token: r["token"].(string), Blob: "sha256:" + hashHex([]byte("123456789")), Size: 9})
	if !errors.Is(err, core.ErrStoreFull) {
		t.Fatalf("expected first admission refusal: %v", err)
	}
	if _, err := e.query(ctx, func() core.Result {
		for _, op := range led.ops {
			if op.Kind == core.OpPutBlob || slices.Contains(op.RequiredFeatures, core.FeatureBlobAdmissionInputs) {
				t.Error("refused blob admission appended an operation or reader marker")
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
