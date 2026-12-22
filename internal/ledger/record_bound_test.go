// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
)

// Enter the real writer, not Append alone: an oversized encoded operation may
// never become a transition, and must not take the board down with it.
func TestEngineRefusesOversizedRecordAndContinues(t *testing.T) {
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
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != "E_TOO_LARGE" || !strings.Contains(ce.Hint, "16777216") || result != nil {
		t.Errorf("oversized operation lacks an ordinary size refusal and hint: result=%v error=%v", result, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Error("refused persistence changed the durable prefix", err)
	}
	if _, _, err := Verify(path); err != nil {
		t.Error("last acknowledged prefix no longer verifies", err)
	}
	if _, err := e.Do(ctx, &core.Op{Kind: core.OpRegister, Name: "later-caller"}); err != nil {
		t.Error("oversized request stopped service for the next caller", err)
	}
	cancel()
	if failure := <-finished; failure != nil {
		t.Error("refused request caused fail-stop", failure)
	}
}

func TestAppendExactNewlineBound(t *testing.T) {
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
