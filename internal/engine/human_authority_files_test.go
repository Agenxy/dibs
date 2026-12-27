// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestProtectedHumanFilesRefuseBeforePrework(t *testing.T) {
	for _, tc := range []struct {
		name string
		call func(context.Context, *Engine) (core.Result, error)
	}{
		{name: "upload", call: func(ctx context.Context, e *Engine) (core.Result, error) {
			return e.HumanPutBlob(ctx, []byte("fixture attachment"), "text/plain")
		}},
		{name: "reply with files", call: func(ctx context.Context, e *Engine) (core.Result, error) {
			// No message exists at this serial. Even on the old code the
			// synthetic attachment cannot become a delivered notification.
			return e.HumanReplyFiles(ctx, 1, []string{"sha256:" + hashHex([]byte("fixture attachment"))}, "fixture-reply")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &humanFileProbeStore{memBlobs: newMemBlobs()}
			e, ledger, ctx := newHumanFileAuthorityFixture(t, store, true)

			before := humanFileAuthorityState(t, ctx, e, ledger)
			if before.human != "" || before.agents != 0 {
				t.Fatalf("expected a running board without a human identity: %+v", before)
			}
			result, err := tc.call(ctx, e)
			var refusal *core.Error
			if result != nil || !errors.As(err, &refusal) || refusal.Code != "E_HUMAN_AUTHORITY" || refusal.Hint == "" {
				t.Errorf("expected an authority refusal before file prework: result=%v error=%v", result, err)
			}
			if after := humanFileAuthorityState(t, ctx, e, ledger); after != before {
				t.Errorf("refused file work changed identity, board, transfer or ledger state: before=%+v after=%+v", before, after)
			}
			if free, put := store.freeCalls.Load(), store.putCalls.Load(); free != 0 || put != 0 {
				t.Errorf("refused file work probed disk space or staged bytes: free=%d put=%d", free, put)
			}
		})
	}
}

func TestOrdinaryHumanUploadStagesOffWriter(t *testing.T) {
	entered, resume := make(chan struct{}), make(chan struct{})
	store := &humanFileProbeStore{
		memBlobs: newMemBlobs(),
		staging: func() {
			close(entered)
			<-resume
		},
	}
	e, _, ctx := newHumanFileAuthorityFixture(t, store, false)
	type outcome struct {
		result core.Result
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := e.HumanPutBlob(ctx, []byte("ordinary attachment"), "text/plain")
		done <- outcome{result: result, err: err}
	}()
	resumed := false
	defer func() {
		if !resumed {
			close(resume)
		}
	}()
	select {
	case <-entered:
	case got := <-done:
		t.Fatalf("ordinary upload stopped before staging: %v %v", got.result, got.err)
	case <-ctx.Done():
		t.Fatal("ordinary upload did not reach staging")
	}

	// Ordinary coordination must advance while upload bytes are blocked in
	// the store. The barrier releases on failure so the writer can shut down.
	if result, err := e.Do(ctx, &core.Op{Kind: core.OpRegister, Name: "file-fixture-worker"}); err != nil || result["token"] == nil {
		t.Fatalf("staging blocked the writer: %v %v", result, err)
	}
	close(resume)
	resumed = true
	select {
	case got := <-done:
		if got.err != nil || got.result["blob"] == nil {
			t.Fatalf("ordinary upload failed after staging: %v %v", got.result, got.err)
		}
	case <-ctx.Done():
		t.Fatal("ordinary upload did not commit after staging")
	}
}

type humanFileProbeStore struct {
	*memBlobs
	freeCalls atomic.Int64
	putCalls  atomic.Int64
	staging   func()
}

func (s *humanFileProbeStore) FreeBytes() (uint64, error) {
	s.freeCalls.Add(1)
	return s.memBlobs.FreeBytes()
}

func (s *humanFileProbeStore) Put(data []byte, maxSize int) (string, int64, error) {
	s.putCalls.Add(1)
	if s.staging != nil {
		s.staging()
	}
	return s.memBlobs.Put(data, maxSize)
}

func newHumanFileAuthorityFixture(t *testing.T, store Store, protected bool) (*Engine, *memLedger, context.Context) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DIBS_DIR", filepath.Join(home, "fixture-profile"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("DIBS_NOTIFY", "off")
	state := core.NewState("authority-files-fixture", core.DefaultLimits())
	ledger := &memLedger{}
	var e *Engine
	if protected {
		e = NewWithHumanAuthorityForTest(state, ledger, deadProber{},
			core.HumanAuthorityPolicy{Protected: true, BoardID: "authority-files-fixture", Generation: 1})
	} else {
		e = New(state, ledger, deadProber{})
	}
	e.SetBlobs(store)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	go e.Run(ctx)
	t.Cleanup(func() {
		cancel()
		<-e.Done()
	})
	return e, ledger, ctx
}

type humanFileState struct {
	human                                     string
	serial, transferNext                      uint64
	agents, blobs, messages, records, staging int
}

func humanFileAuthorityState(t *testing.T, ctx context.Context, e *Engine, ledger *memLedger) humanFileState {
	t.Helper()
	var state humanFileState
	if _, err := e.query(ctx, func() core.Result {
		state = humanFileState{
			human: e.humanIdentityLocked(), serial: e.state.Serial, transferNext: e.transferNext,
			agents: len(e.state.Agents), blobs: len(e.state.Blobs), messages: len(e.state.Messages),
			records: len(ledger.ops), staging: len(e.transfers),
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return state
}
