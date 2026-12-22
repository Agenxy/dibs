// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
)

// Enter the real writer, not Append alone: an oversized encoded operation may
// never get an acknowledgement, even when core accepted its transition.
func TestEngineDoesNotAcknowledgeUnreadableRecord(t *testing.T) {
	l, path := newLedger(t)
	e := engine.New(core.NewState("test", core.DefaultLimits()), l, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan any, 1)
	go func() { defer func() { failure := recover(); cancel(); finished <- failure }(); e.Run(ctx) }()
	r, err := e.Do(ctx, &core.Op{Kind: core.OpRegister, Name: "writer"})
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Description is intentionally an otherwise unused field on check_in.
	// This tests the persistence boundary independently of tool-shape limits.
	result, err := e.Do(ctx, &core.Op{Kind: core.OpAckBoard, Token: r["token"].(string), Description: strings.Repeat("x", 1<<24)})
	if err == nil || result != nil {
		t.Errorf("oversized operation acknowledged: result=%v error=%v", result, err)
	}
	cancel()
	failure := <-finished
	if !strings.Contains(fmt.Sprint(failure), "ledger persistence failure") {
		t.Errorf("writer did not fail-stop on unreadable persistence: %v", failure)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Error("refused persistence changed the durable prefix", err)
	}
	if _, _, err := Verify(path); err != nil {
		t.Error("last acknowledged prefix no longer verifies", err)
	}
}

func TestAppendAndVerifierShareExactNewlineBound(t *testing.T) {
	for _, extra := range []int{0, 1} {
		t.Run(fmt.Sprintf("extra-%d", extra), func(t *testing.T) {
			l, path := newLedger(t)
			op := &core.Op{Kind: core.OpAckBoard, Description: "x"}
			base, err := json.Marshal(Line{S: 1, T: t0, N: "test", E: op.Kind, Op: op})
			if err != nil {
				t.Fatal(err)
			}
			// Description is public and unchanged by EncryptOp. Replacing its
			// initial byte makes the entire record exactly bound+extra bytes.
			op.Description = strings.Repeat("x", MaxRecordBytes-len(base)+extra)
			err = l.Append(1, t0, op)
			if (err != nil) != (extra != 0) {
				t.Fatalf("encoded boundary mismatch: extra=%d err=%v", extra, err)
			}
			raw, readErr := os.ReadFile(path)
			wantBytes, wantLines := MaxRecordBytes, 1
			if extra != 0 {
				wantBytes, wantLines = 0, 0
				if l.HeadHash() != genesis {
					t.Fatal("refused record advanced the durable head")
				}
			}
			if readErr != nil || len(raw) != wantBytes {
				t.Fatalf("boundary wrote wrong bytes: got=%d want=%d err=%v", len(raw), wantBytes, readErr)
			}
			if n, _, err := Verify(path); err != nil || n != wantLines {
				t.Fatalf("writer and verifier disagree at the boundary: lines=%d err=%v", n, err)
			}
		})
	}
}
