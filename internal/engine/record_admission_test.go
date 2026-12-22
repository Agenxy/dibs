// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
)

func TestOversizedRecordRefusalPreservesStateAndService(t *testing.T) {
	// Keep the one-second maintenance sweep from inserting its own legitimate
	// reader fence between observations of a refused call on a loaded host.
	// All state/byte/no-fence assertions below remain exact.
	synctest.Test(t, testOversizedRecordRefusalPreservesStateAndService)
}

func testOversizedRecordRefusalPreservesStateAndService(t *testing.T) {
	dir := t.TempDir()
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ledger.jsonl")
	disk, err := ledger.Open(path, "record-admission", box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = disk.Close() })
	limits := core.DefaultLimits()
	limits.MaxBodyBytes = 18 << 20 // deliberately high embedding policy, not a config knob
	e := New(core.NewState("record-admission", limits), disk, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fault := make(chan any, 1)
	go func() { defer func() { cancel(); fault <- recover() }(); e.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if failure := <-fault; failure != nil {
			t.Error("size refusal stopped the board:", failure)
		}
	})
	reg, err := e.Do(ctx, &core.Op{Kind: core.OpRegister, Name: "sender"})
	if err != nil {
		t.Fatal(err)
	}
	token := reg["token"].(string)
	if _, err := e.Do(ctx, &core.Op{Kind: core.OpRegister, Name: "recipient"}); err != nil {
		t.Fatal(err)
	}
	state := func() []byte {
		t.Helper()
		var raw []byte
		if _, err := e.query(ctx, func() core.Result {
			var encodeErr error
			raw, encodeErr = stateBytes(e.state)
			if encodeErr != nil {
				t.Error(encodeErr)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	beforeState := state()
	beforeDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"unused-field", "large-send", "internal-blob"} {
		op := &core.Op{Kind: core.OpAckBoard, Token: token, Description: strings.Repeat("x", 16<<20)}
		if kind == "large-send" {
			op = &core.Op{Kind: core.OpSendMessage, Token: token, To: "recipient", MsgType: core.MsgNotify, Body: strings.Repeat("x", 17<<20)}
		}
		if kind == "internal-blob" {
			// Enter the same writer door internal generated ops use, without
			// calling public Do/Admit. No reader fence may precede refusal.
			op.Kind, op.Blob, op.Size = core.OpPutBlob, "sha256:"+strings.Repeat("a", 64), 1
			_, queryErr := e.query(ctx, func() core.Result {
				_, err = e.applyAndLedger(op, time.Now())
				return nil
			})
			if queryErr != nil {
				t.Fatal(queryErr)
			}
		} else {
			_, err = e.Do(ctx, op)
		}
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Code != "E_TOO_LARGE" || !strings.Contains(ce.Hint, "16777216") {
			t.Fatal(kind, "expected recoverable record-size refusal with a limit hint:", err)
		}
		if !bytes.Equal(beforeState, state()) {
			t.Error(kind, "refused operation changed replayable state")
		}
		afterDisk, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(beforeDisk, afterDisk) {
			t.Fatal(kind, "refused operation changed durable bytes:", err)
		}
	}
	if _, err := e.Do(ctx, &core.Op{Kind: core.OpRegister, Name: "other-caller"}); err != nil {
		t.Fatal("board stopped serving another caller:", err)
	}
	if _, _, err := ledger.Verify(path); err != nil {
		t.Fatal("subsequent acknowledged prefix is invalid:", err)
	}
}
