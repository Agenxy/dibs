// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// This unchanged probe also compiles on the pre-decision reader. Its measured
// baseline freezes the legacy nil-carrier fold, including errors and eviction
// ordering, rather than merely comparing two paths sharing the new planner.
func TestLegacyBlobFoldFingerprint(t *testing.T) {
	var outcomes []any
	for _, scenario := range []string{"cap", "ttl", "dedup", "owner", "quota", "full"} {
		limits := DefaultLimits()
		limits.MaxBlobSize, limits.BlobStoreBytes, limits.PerAgentBlobBytes = 8, 12, 32
		s := NewState("legacy-blob", limits)
		ackReg(t, s, "worker", "worker", t0)
		ackReg(t, s, "other", "other", t0)
		putBlob(t, s, "worker", "old1", t0)
		putBlob(t, s, "other", "old2", t0)
		putBlob(t, s, "worker", "old3", t0)
		op := &Op{Kind: OpPutBlob, Token: "worker", Blob: blobID("incoming"), Size: 8}
		switch scenario {
		case "ttl":
			s.Limits.BlobTTL = time.Minute
		case "dedup":
			op.Blob, op.Size = blobID("old1"), 0
		case "owner":
			op.Blob, op.Size = blobID("old2"), 0
		case "quota":
			s.Limits.PerAgentBlobBytes = 8
		case "full":
			s.Limits.MaxBlobSize, op.Size = 16, 16
		}
		res, events, err := s.Apply(op, t0.Add(2*time.Minute))
		message := ""
		if err != nil {
			message = err.Error()
		}
		outcomes = append(outcomes, struct {
			Scenario string
			State    *State
			Result   Result
			Events   []Event
			Error    string
		}{scenario, s, res, events, message})
	}
	raw, err := json.Marshal(outcomes)
	if err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprintf("%x", sha256.Sum256(raw))
	t.Logf("legacy nil-carrier fold sha256=%s", got)
	// Measured on the pre-change 0dc0ac46 tree (also PR903 head3453540a).
	const want = "9ea358e0e47e8076550a71a185ce0e9f8ed609449f588a8e7135afd1e4497b1c"
	if got != want {
		t.Fatalf("legacy blob fold changed: %s", got)
	}
}
