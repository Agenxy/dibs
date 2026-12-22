// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"
)

func blobAdmissionBoard(t *testing.T, ttl bool) *State {
	t.Helper()
	limits := DefaultLimits()
	limits.MaxBlobSize, limits.BlobStoreBytes, limits.PerAgentBlobBytes = 8, 12, 32
	s := NewState("blob-decisions", limits)
	ackReg(t, s, "worker", "worker", t0)
	ackReg(t, s, "other", "other", t0)
	putBlob(t, s, "worker", "old1", t0)
	putBlob(t, s, "other", "old2", t0)
	putBlob(t, s, "worker", "old3", t0)
	if ttl {
		s.Limits.BlobTTL = time.Minute
	}
	return s
}

func TestRecordedBlobDecisionPreservesPolicyAndReplaysWithoutLimits(t *testing.T) {
	for _, ttl := range []bool{false, true} {
		name := map[bool]string{false: "cap", true: "ttl"}[ttl]
		t.Run(name, func(t *testing.T) {
			legacy, modern := blobAdmissionBoard(t, ttl), blobAdmissionBoard(t, ttl)
			now := t0.Add(2 * time.Minute)
			op := &Op{Kind: OpPutBlob, Token: "worker", Blob: blobID("incoming"), Size: 8, Mime: "text/plain"}
			oldResult, oldEvents, err := legacy.Apply(op, now)
			if err != nil {
				t.Fatal("legacy setup", err)
			}
			before, err := json.Marshal(modern)
			if err != nil {
				t.Fatal(err)
			}
			decision, err := modern.PlanBlobAdmission(op, now)
			if err != nil {
				t.Fatal(err)
			}
			after, err := json.Marshal(modern)
			if err != nil || string(before) != string(after) {
				t.Fatal("planning mutated replayable state", err)
			}
			want := &BlobAdmission{
				StoreBytes: 12, MaxBlobSize: 8, PerAgentBytes: 32,
				TTL: modern.Limits.BlobTTL, Grace: modern.Limits.BlobGraceWindow, EvaluatedAt: now,
			}
			if !reflect.DeepEqual(decision, want) ||
				len(oldEvents) == 0 || oldEvents[0].Data["cause"] != name {
				t.Fatalf("missing fixed-size effective policy or baseline event: %+v %v", decision, oldEvents)
			}
			// This is replay, not ingress. Both caps and TTL/grace now differ.
			modern.Limits.MaxBlobSize, modern.Limits.BlobStoreBytes, modern.Limits.PerAgentBlobBytes = 1, 1, 1
			modern.Limits.BlobTTL, modern.Limits.BlobGraceWindow = 0, 0
			op.BlobAdmission = decision
			newResult, newEvents, err := modern.Apply(op, now)
			if err != nil {
				t.Fatal("recorded admission was re-evaluated", err)
			}
			if !reflect.DeepEqual(oldResult, newResult) || !reflect.DeepEqual(oldEvents, newEvents) ||
				!reflect.DeepEqual(legacy.Blobs, modern.Blobs) || legacy.Serial != modern.Serial {
				t.Fatalf("recorded fold changed result, events, registry or serial: old=%v new=%v", oldEvents, newEvents)
			}
		})
	}
}

func TestBlobDecisionDedupAndCanonicalOwnership(t *testing.T) {
	s := blobAdmissionBoard(t, false)
	op := &Op{Kind: OpPutBlob, Token: "worker", Blob: blobID("old2"), Size: 0}
	s.Limits.PerAgentBlobBytes = 8 // worker already owns eight, not zero plus claimed zero
	if _, err := s.PlanBlobAdmission(op, t0); !errors.Is(err, ErrQuota) {
		t.Fatalf("ownership ignored canonical size: %v", err)
	}
	op.Blob = blobID("old1")
	decision, err := s.PlanBlobAdmission(op, t0)
	if err != nil || decision == nil {
		t.Fatalf("owner dedup charged quota or evicted: %+v %v", decision, err)
	}
	op.BlobAdmission = decision
	before := s.Serial
	result, events, err := s.Apply(op, t0)
	if err != nil || result["deduped"] != true || result["size"] != int64(4) || len(events) != 0 || s.Serial != before {
		t.Fatalf("dedup changed registry/serial or canonical reply: %v %v %v", result, events, err)
	}
	s.Limits.PerAgentBlobBytes = 12
	op.Blob, op.BlobAdmission = blobID("old2"), nil
	decision, err = s.PlanBlobAdmission(op, t0)
	if err != nil {
		t.Fatal(err)
	}
	op.BlobAdmission = decision
	result, events, err = s.Apply(op, t0)
	if err != nil || result["deduped"] != false || result["size"] != int64(4) ||
		len(events) != 1 || events[0].Type != "blob.owner_added" || !s.Blobs[op.Blob].Owners["worker"] {
		t.Fatalf("ownership grant changed: %v %v %v", result, events, err)
	}
}

func TestLegacyBlobAdmissionStillUsesLegacyLimits(t *testing.T) {
	s := blobAdmissionBoard(t, false)
	s.Limits.MaxBlobSize = 1
	op := &Op{Kind: OpPutBlob, Token: "worker", Blob: blobID("past"), Size: 4}
	if _, _, err := s.Apply(op, t0); err == nil {
		t.Fatal("nil decision reinterpreted an old ledger entry")
	}
	if _, err := s.PlanBlobAdmission(op, t0); err == nil {
		t.Fatal("new ingress ignored max blob size")
	}
}

func TestBlobPlanningRefusalsNeverMutateState(t *testing.T) {
	for _, refusal := range []string{"kind", "empty", "id", "negative", "size", "mime", "actor", "quota", "store"} {
		t.Run(refusal, func(t *testing.T) {
			s := blobAdmissionBoard(t, false)
			op := &Op{Kind: OpPutBlob, Token: "worker", Blob: blobID("new"), Size: 4}
			switch refusal {
			case "kind":
				op.Kind = OpAckBoard
			case "empty":
				op.Blob = ""
			case "id":
				op.Blob = "not-a-blob"
			case "negative":
				op.Size = -1
			case "size":
				op.Size = 9
			case "mime":
				op.Mime = "invalid mime"
			case "actor":
				op.Token = "missing"
			case "quota":
				s.Limits.PerAgentBlobBytes = 8
			case "store":
				s.Limits.MaxBlobSize, op.Size = 16, 16
			}
			before, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			if plan, err := s.PlanBlobAdmission(op, t0); err == nil || plan != nil {
				t.Fatalf("refusal returned a plan: %v %v", plan, err)
			}
			after, err := json.Marshal(s)
			if err != nil || string(before) != string(after) {
				t.Fatal("refused plan changed replayable state", err)
			}
		})
	}
	s := blobAdmissionBoard(t, false)
	if err := s.Admit(&Op{Kind: OpAckBoard, Token: "worker", BlobAdmission: &BlobAdmission{}}); err == nil {
		t.Fatal("non-blob operation accepted the writer-only decision carrier")
	}
}

func TestBlobAdmissionWireFieldsAreFrozen(t *testing.T) {
	for _, tc := range []struct {
		value any
		want  string
	}{
		{
			&BlobAdmission{
				StoreBytes: 12, MaxBlobSize: 8, PerAgentBytes: 32,
				TTL: time.Minute, EvaluatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			},
			`{"store_bytes":12,"max_blob_size":8,"per_agent_bytes":32,"ttl_ns":60000000000,"grace_ns":0,"evaluated_at":"2026-01-02T03:04:05Z"}`,
		},
	} {
		raw, err := json.Marshal(tc.value)
		if err != nil || string(raw) != tc.want {
			t.Fatalf("recorded decision wire format changed: %s %v", raw, err)
		}
	}
	var legacy, accepted Op
	if err := json.Unmarshal([]byte(`{}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"blob_admission":{}}`), &accepted); err != nil {
		t.Fatal(err)
	}
	if legacy.BlobAdmission != nil || accepted.BlobAdmission == nil {
		t.Fatal("omitted legacy and empty accepted decisions became indistinguishable")
	}
}

func TestBlobInputsUseRecordedGCClock(t *testing.T) {
	s := blobAdmissionBoard(t, false)
	op := &Op{Kind: OpPutBlob, Token: "worker", Blob: blobID("incoming"), Size: 8}
	var err error
	op.BlobAdmission, err = s.PlanBlobAdmission(op, t0.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	// GC uses the recorded evaluation time, not an incidental replay time.
	// Event and creation timestamps still belong to the ledger operation.
	when := t0.Add(8 * 24 * time.Hour)
	_, events, err := s.Apply(op, when)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, event := range events {
		if event.Type == "blob.evicted" {
			count++
			if event.Data["cause"] != "cap" || !event.TS.Equal(when) {
				t.Fatal("GC clock or ledger timestamp changed", event)
			}
		}
	}
	if count != 2 || !s.Blobs[op.Blob].CreatedAt.Equal(when) {
		t.Fatal("recorded GC clock changed the transition")
	}
}
