// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// continuationBoard is a running engine with a Codex-shaped agent whose wake
// command is a stand-in that succeeds, so a wake is delivered through the
// production path and nothing real starts.
type continuationBoard struct {
	e     *Engine
	ctx   context.Context
	token string
}

const contThread = "0199a0b1-c2d3-4e5f-8a9b-0c1d2e3f4a5b"

func newContinuationBoard(t *testing.T) *continuationBoard {
	t.Helper()
	if _, err := os.Stat("/usr/bin/true"); err != nil {
		t.Skip("no /usr/bin/true on this platform")
	}
	t.Setenv("CODEX_HOME", t.TempDir()) // never the operator's threads
	e := New(core.NewState("test", core.DefaultLimits()), &memLedger{}, deadProber{})
	e.SetWakeCommands(map[string]WakeCommand{"codex": {Argv: []string{"/usr/bin/true", "{thread}"}}})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	stopWakeTimersOnCleanup(t, e)
	go e.Run(ctx)
	res, err := e.Do(ctx, &core.Op{
		Kind: core.OpRegister, Name: "worker", Nonce: "n-worker-0123456789abcdef",
		AgentKind: core.KindPersistent, SessionID: contThread,
		Agent: &core.AgentInfo{Harness: "Codex", CWD: t.TempDir()},
	})
	if err != nil {
		t.Fatalf("setup: register: %v", err)
	}
	b := &continuationBoard{e: e, ctx: ctx, token: res["token"].(string)}
	if _, err := e.Do(ctx, &core.Op{Kind: core.OpAckBoard, Token: b.token}); err != nil {
		t.Fatalf("setup: check_in: %v", err)
	}
	return b
}

func (b *continuationBoard) declare(t *testing.T, text, waiting string) {
	t.Helper()
	if _, err := b.e.Do(b.ctx, &core.Op{
		Kind: core.OpSetSlot, Token: b.token, SlotID: "s1", Text: text, Waiting: waiting,
	}); err != nil {
		t.Fatalf("setup: declare: %v", err)
	}
}

// wake delivers a wake through the path every wake takes.
func (b *continuationBoard) wake(t *testing.T) {
	t.Helper()
	// Refusals are Debug-level. Preserve the actual production decision's
	// evidence when this setup times out, rather than guessing why it refused.
	var wakeLog continuationWakeLog
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&wakeLog, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(previous)
	// A real wake needs actual outstanding mail. A synthetic event with an
	// empty inbox now correctly settles without starting a turn (#7810).
	sender, err := b.e.Do(b.ctx, &core.Op{
		Kind: core.OpRegister, Name: "wake-sender",
		Nonce: "wake-fixture-0123456789abcdef", AgentKind: core.KindPersistent,
	})
	if err != nil {
		t.Fatal("wake sender setup:", err)
	}
	sentAt := time.Now()
	mail, err := b.e.Do(b.ctx, &core.Op{
		Kind: core.OpSendMessage, Token: sender["token"].(string),
		To: "worker", MsgType: core.MsgHandoff, Body: "wake fixture",
	})
	if err != nil {
		t.Fatal("wake mail setup:", err)
	}
	// The send is the production wake door. Observe its actual successful
	// command exit; manually planning another wake would spend a second
	// attempt and collide with the original event's successful cooldown.
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(3 * time.Second)
	for {
		r, err := b.e.query(b.ctx, func() core.Result {
			b.e.wakers.mu.Lock()
			defer b.e.wakers.mu.Unlock()
			return core.Result{"done": b.e.wakers.dibsTurn["worker"].at.After(sentAt) && !b.e.wakers.running["worker"]}
		})
		if err != nil {
			t.Fatal(err)
		}
		if r["done"] == true {
			break
		}
		select {
		case <-ticker.C:
		case <-deadline:
			t.Fatalf("setup: original send never delivered a Dibs-started turn\nactual wake log:\n%s", wakeLog.String())
		}
	}
	if _, err := b.e.Do(b.ctx, &core.Op{Kind: core.OpAckMessage, Token: b.token, MsgSerial: mail["msg_serial"].(uint64)}); err != nil {
		t.Fatal("wake mail acknowledgement:", err)
	}
}

func (b *continuationBoard) stop(t *testing.T, stopActive bool) core.Result {
	t.Helper()
	got, err := b.e.HookPoll(b.ctx, contThread, "Stop", "", stopActive, true) // strict: Codex
	if err != nil {
		t.Fatalf("hook_poll: %v", err)
	}
	return got
}

func continued(r core.Result) bool { return r["decision"] == "block" }

func TestStopLeavesOpenWorkToTheAgent(t *testing.T) {
	b := newContinuationBoard(t)
	const work = "Implementing approved VZ durable resume as stacked C"
	b.declare(t, work, "")
	b.wake(t)

	got := b.stop(t, false)
	if continued(got) {
		t.Fatalf("open work interrupted the end of a Dibs-started turn: %v", got)
	}
	if strings.Contains(fmt.Sprint(got), work) {
		t.Fatal("Stop quoted an open declaration without any new mail")
	}
	if _, err := b.e.query(b.ctx, func() core.Result {
		if _, ended := b.e.turnEnded["worker"]; !ended {
			t.Error("Stop did not record the actual end of the turn")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// And everything that must not be continued is not.
func TestStopLetsTurnsEndWithoutNewMail(t *testing.T) {
	t.Run("no Dibs wake: a person started this turn", func(t *testing.T) {
		b := newContinuationBoard(t)
		b.declare(t, "some work", "")
		if continued(b.stop(t, false)) {
			t.Error("continued a turn Dibs did not start")
		}
	})
	t.Run("a person prompted after the wake", func(t *testing.T) {
		b := newContinuationBoard(t)
		b.declare(t, "some work", "")
		b.wake(t)
		if _, err := b.e.HookPoll(b.ctx, contThread, "UserPromptSubmit", "", false, false); err != nil {
			t.Fatal(err)
		}
		if continued(b.stop(t, false)) {
			t.Error("continued a turn after a person prompted: the turn is ending to hand back to them")
		}
	})
	t.Run("the declaration is waiting", func(t *testing.T) {
		b := newContinuationBoard(t)
		b.declare(t, "PR #1700 merge", "ci")
		b.wake(t)
		if continued(b.stop(t, false)) {
			t.Error("continued an agent whose declaration says it is blocked")
		}
	})
	t.Run("nothing declared", func(t *testing.T) {
		b := newContinuationBoard(t)
		b.wake(t)
		if continued(b.stop(t, false)) {
			t.Error("continued an agent with no declared work")
		}
	})
	t.Run("a Stop hook already continued this turn", func(t *testing.T) {
		b := newContinuationBoard(t)
		b.declare(t, "some work", "")
		b.wake(t)
		if continued(b.stop(t, true)) {
			t.Error("continued a turn Codex reports a Stop hook already continued")
		}
	})
}

// stopWakeTimersOnCleanup stops every deferred wake the engine armed, when the
// test ends. A deferred wake is a time.AfterFunc that reads package state
// (peerAlive) when it fires, and one armed by a test that sent mail fired
// seconds later inside a DIFFERENT test that was rewriting that variable: a
// data race the race detector pinned on the innocent test.
func stopWakeTimersOnCleanup(t *testing.T, e *Engine) {
	t.Helper()
	t.Cleanup(func() {
		e.wakers.mu.Lock()
		defer e.wakers.mu.Unlock()
		for _, tm := range e.wakers.deferred {
			tm.Stop()
		}
		e.wakers.deferred = nil
	})
}

// The writer loop and wake runner can log concurrently with the failure read.
// Keep a bounded tail so repeated cooldown refusals do not bury the verdict.
type continuationWakeLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *continuationWakeLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n, err := l.buf.Write(p)
	if l.buf.Len() > 8192 {
		l.buf.Next(l.buf.Len() - 8192)
	}
	return n, err
}

func (l *continuationWakeLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}
