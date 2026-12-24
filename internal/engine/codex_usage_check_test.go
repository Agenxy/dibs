// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

type usageCheckFixture struct {
	*acceptedContactFixture
	path  string
	write func(map[string]any)
}

func newUsageCheckFixture(t *testing.T) usageCheckFixture {
	t.Helper()
	return usageCheckFixtureFrom(t, newAcceptedContactFixture(t))
}

func usageCheckFixtureFrom(t *testing.T, f *acceptedContactFixture) usageCheckFixture {
	t.Helper()
	dir := filepath.Join(os.Getenv("CODEX_HOME"), "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-usage-check-"+testcodexipc.Thread+".jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	enc := json.NewEncoder(file)
	if err := enc.Encode(map[string]any{"type": "session_meta", "payload": map[string]string{"id": testcodexipc.Thread}}); err != nil {
		t.Fatal(err)
	}
	write := func(p map[string]any) {
		t.Helper()
		if err := enc.Encode(map[string]any{"type": "event_msg", "timestamp": time.Now().UTC(), "payload": p}); err != nil {
			t.Fatal(err)
		}
	}
	f.send(t, core.MsgRequest, 1)
	reset := time.Now().Add(24 * time.Hour)
	day, suffix := reset.Day(), "th"
	if day%100 < 11 || day%100 > 13 {
		switch day % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	resetText := reset.Format("Jan ") + strconv.Itoa(day) + suffix + reset.Format(", 2006 3:04 PM")
	write(map[string]any{"type": "task_started", "turn_id": "limited"})
	write(map[string]any{
		"type": "task_complete", "turn_id": "limited", "last_agent_message": nil,
		"error": map[string]any{"codex_error_info": "usage_limit_exceeded", "message": "try again at " + resetText + "."},
	})
	deadline := time.Now().Add(3 * time.Second)
	for {
		v, err := f.e.query(f.ctx, func() core.Result { return core.Result{"ready": f.e.codexTurnCauses["worker"].cause == "usage_limit"} })
		if err != nil {
			t.Fatal(err)
		}
		if v["ready"] == true {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("setup: failure was not observed")
		}
		<-time.After(10 * time.Millisecond)
	}
	return usageCheckFixture{f, path, write}
}

func waitUsageReceipt(t *testing.T, f usageCheckFixture, id uint64, status string) core.Result {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		r, err := f.e.query(f.ctx, func() core.Result {
			return f.e.senderWakeView(f.e.state.Agents["worker"], f.e.state.Messages[id], time.Now())
		})
		if err != nil {
			t.Fatal(err)
		}
		if r["usage_wake"] == status {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatalf("usage receipt never became %s: %v", status, r)
		}
		<-time.After(10 * time.Millisecond)
	}
}

func TestUsageCheckReportsHeldAndPublishesSenderOutcome(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "usage.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logFile, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(previousLogger); _ = logFile.Close() })
	f := newUsageCheckFixture(t)
	sock, _ := listeningSession(t)
	// The stock socket fixture shares the Codex fixture's UUID. Give this
	// independent sender its own real sidecar identity before discovery.
	sid := "8c3f0a11-2b44-4d90-9e57-1f2a3b4c5d6e"
	sidecar, err := json.Marshal(map[string]any{"pid": 999001, "sessionId": sid, "cwd": "/w"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".claude", "sessions", "999001.json"), sidecar, 0o600); err != nil {
		t.Fatal(err)
	}
	f.e.refreshPeersNow()
	f.sender = f.senderWakeOp(t, &core.Op{
		Kind: core.OpRegister, Name: "outcome-sender", SessionID: sid,
		Agent: &core.AgentInfo{Harness: "Claude Code", CWD: "/w"},
	})["token"].(string)
	wire := make(chan string, 1)
	go func() { wire <- readAll(t, sock) }()
	send := func() uint64 {
		t.Helper()
		r := f.senderWakeOp(t, &core.Op{Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgRequest, Body: "after limit"})
		v, _ := r["queue_wake"].(core.Result)
		if v["scope"] != "message" || v["usage_wake"] != "check_pending" || v["cause"] != "usage_limit" || v["usage_limit_at"] == nil || v["stated_reset_at"] == nil || v["native_delivery"] != nil {
			t.Fatalf("immediate send misrepresented old acceptance or missed known evidence: %v", r)
		}
		return r["msg_serial"].(uint64)
	}
	first := send()
	held := waitUsageReceipt(t, f, first, "held")
	if held["requires_event"] != true || held["next_attempt_after"] == nil {
		t.Fatalf("hold has no event/backoff boundary: %v", held)
	}
	second := send()
	waitUsageReceipt(t, f, second, "held")
	// No sender inbox/check_in/read_mail runs before this actual socket input.
	select {
	case text := <-wire:
		if !strings.Contains(text, "wake held") || !strings.Contains(text, "#"+strconv.FormatUint(first, 10)) || !strings.Contains(text, "#"+strconv.FormatUint(second, 10)) {
			t.Fatalf("settled cohort did not reach sender socket: %s", text)
		}
	case <-time.After(3 * time.Second):
		v, _ := f.e.query(f.ctx, func() core.Result {
			l := f.e.state.AgentByToken(f.sender)
			return core.Result{"agent": l, "keys": f.e.freshCommandKeys(l.ID, time.Now()), "notices": f.e.pendingNotices(l.ID), "socket": f.e.mightReachOverSocket(l), "route": f.e.hasWakeRoute(l)}
		})
		t.Fatalf("settled hold did not wake the sender: %v", v)
	}
	if got := len(f.ipc.Inputs()); got != 1 {
		t.Fatalf("backoff attempted app input: %d", got)
	}
	logs, err := os.ReadFile(logPath)
	if err != nil || !strings.Contains(string(logs), `level=INFO msg="ChatGPT usage-limit wake held"`) || !strings.Contains(string(logs), "requires_event=true") {
		t.Fatalf("held wake was invisible at Info: %s %v", logs, err)
	}
	// Reconsider the exact same delivery event through the production entry.
	// No source state changed, so neither per-message notice is recreated.
	var before map[uint64]time.Time
	_, err = f.e.query(f.ctx, func() core.Result {
		before = map[uint64]time.Time{}
		for _, n := range f.e.notices["outcome-sender"] {
			if n.Kind == senderUsageWake {
				before[n.Msg] = n.At
			}
		}
		f.e.maybeWake(core.Event{Type: "message.sent", To: "worker", Serial: second, Data: map[string]any{"msg_type": core.MsgRequest}})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		v, err := f.e.query(f.ctx, func() core.Result {
			if f.e.currentUsageWake(f.e.state.Agents["worker"]).checking {
				return core.Result{"pending": true}
			}
			for _, n := range f.e.notices["outcome-sender"] {
				if n.Kind == senderUsageWake && !n.At.Equal(before[n.Msg]) {
					return core.Result{"duplicate": true}
				}
			}
			return nil
		})
		if err != nil || v["duplicate"] == true {
			t.Fatalf("unchanged hold repeated its message update: %v %v", v, err)
		}
		if v["pending"] != true {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("repeated event did not finish its check")
		}
		<-time.After(10 * time.Millisecond)
	}
	read, err := f.e.ReadMail(f.ctx, f.sender, first, false)
	if err != nil {
		t.Fatal(err)
	}
	if view, _ := read["queue_wake"].(core.Result); view["usage_wake"] != "held" {
		t.Fatalf("read_mail disagrees with delivered hold: %v", read)
	}
}

func TestUsageCheckUnknownOrNewerSuccessAttemptsInput(t *testing.T) {
	for _, mode := range []string{"missing-rollout", "newer-success"} {
		t.Run(mode, func(t *testing.T) {
			f := newUsageCheckFixture(t)
			stopSenderWakeWatcher(t, f.acceptedContactFixture)
			if mode == "missing-rollout" {
				if err := os.Remove(f.path); err != nil {
					t.Fatal(err)
				}
			} else {
				f.write(map[string]any{"type": "task_started", "turn_id": "ok"})
				f.write(map[string]any{"type": "task_complete", "turn_id": "ok", "last_agent_message": "success"})
			}
			r := f.senderWakeOp(t, &core.Op{Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgRequest, Body: "new event"})
			id := r["msg_serial"].(uint64)
			awaitNative(t, f.ipc, 2)
			if mode == "newer-success" {
				waitWakeDone(t, f.e, "worker")
				v, err := f.e.query(f.ctx, func() core.Result {
					return f.e.queueWakeView(f.e.state.Agents["worker"], time.Now())
				})
				if err != nil || v["native_delivery"] != "accepted" || v["usage_wake"] != nil {
					t.Fatalf("successful recovery did not restore ordinary accepted delivery: %v %v", v, err)
				}
				return
			}
			v := waitUsageReceipt(t, f, id, "attempted")
			if v["accepted"] != true || v["native_delivery"] != "accepted" {
				t.Fatalf("actual app result missing: %v", v)
			}
			if mode == "missing-rollout" && v["rollout_evidence"] != "unknown" {
				t.Fatalf("missing evidence was not unknown: %v", v)
			}
		})
	}
}

func TestUsageProbeBackoffIsBounded(t *testing.T) {
	for i, want := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 15 * time.Minute} {
		if got := usageProbeDelay(i); got != want {
			t.Fatalf("attempt %d delay %s want %s", i, got, want)
		}
	}
}

func TestUsageBackoffAllowsOneNewEventAndRetainsTheResetHint(t *testing.T) {
	f := newUsageCheckFixture(t)
	send := func() uint64 {
		return f.senderWakeOp(t, &core.Op{Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgRequest, Body: "event-driven recovery"})["msg_serial"].(uint64)
	}
	first := send()
	waitUsageReceipt(t, f, first, "held")
	// Age only this private fixture's already-proved backoff boundary. The
	// original reset remains a day ahead; no production delay is shortened.
	_, err := f.e.query(f.ctx, func() core.Result {
		f.e.currentUsageWake(f.e.state.Agents["worker"]).after = time.Now().Add(-time.Second)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	second := send()
	awaitNative(t, f.ipc, 2)
	v := waitUsageReceipt(t, f, second, "attempted")
	after, ok := v["next_attempt_after"].(time.Time)
	if !ok || time.Until(after) < time.Minute || time.Until(after) > 2*time.Minute {
		t.Fatalf("second boundary not exponential: %v", v)
	}
	if reset, ok := v["stated_reset_at"].(time.Time); !ok || !reset.After(after) {
		t.Fatalf("reset hint was treated as attempt prohibition: %v", v)
	}
	third := send()
	waitUsageReceipt(t, f, third, "held")
	if got := len(f.ipc.Inputs()); got != 2 {
		t.Fatalf("new event inside backoff ran another attempt: %d", got)
	}
}

func TestUsageCauseIsReconstructedAfterActualEngineRestart(t *testing.T) {
	f := newUsageCheckFixture(t)
	stopSenderWakeWatcher(t, f.acceptedContactFixture)
	var folded *core.State
	var argv []string
	foldResult, err := f.e.query(f.ctx, func() core.Result {
		folded = core.NewState("native-app", core.DefaultLimits())
		for _, op := range f.e.led.(*memLedger).ops {
			if _, _, err := folded.Apply(op, time.Now()); err != nil {
				return core.Result{"error": err}
			}
		}
		f.e.wakers.mu.Lock()
		argv = append(argv, f.e.wakers.byHarness["codex"].argv...)
		f.e.wakers.mu.Unlock()
		return nil
	})
	if err != nil || foldResult["error"] != nil {
		t.Fatalf("setup replay failed: %v %v", foldResult, err)
	}
	if folded == nil || folded.Agents["worker"].CodexTurnReport == nil {
		t.Fatal("setup: durable failure absent after fold")
	}
	restarted := New(folded, &memLedger{}, deadProber{})
	if len(restarted.codexTurnCauses) != 0 {
		t.Fatal("new engine inherited a derived cause")
	}
	restarted.SetWakeCommands(map[string]WakeCommand{"codex": {Argv: argv}})
	ctx, cancel := context.WithCancel(context.Background())
	go restarted.Run(ctx)
	t.Cleanup(func() { cancel(); <-restarted.Done() })
	f.acceptedContactFixture = &acceptedContactFixture{restarted, ctx, f.ipc, f.worker, f.sender}
	r := f.senderWakeOp(t, &core.Op{Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgRequest, Body: "after restart"})
	v := waitUsageReceipt(t, f, r["msg_serial"].(uint64), "held")
	if v["cause"] != "usage_limit" || v["stated_reset_at"] == nil {
		t.Fatalf("fresh read did not reconstruct lost cause: %v", v)
	}
	if got := len(f.ipc.Inputs()); got != 1 {
		t.Fatalf("restart ignored positive limit evidence: %d", got)
	}
}

func TestUsageHoldCannotMoveToAReboundThread(t *testing.T) {
	f := newUsageCheckFixture(t)
	r := f.senderWakeOp(t, &core.Op{Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgRequest, Body: "old binding"})
	waitUsageReceipt(t, f, r["msg_serial"].(uint64), "held")
	f.senderWakeOp(t, &core.Op{Kind: core.OpBindSession, Token: f.worker, SessionID: "8c3f0a11-2b44-4d90-9e57-1f2a3b4c5d6e", V7Semantics: true})
	v, err := f.e.query(f.ctx, func() core.Result {
		l := f.e.state.Agents["worker"]
		return core.Result{"current": evidenceUsageState(f.e, l), "thread": threadIDOf(l)}
	})
	if err != nil || v["thread"] == testcodexipc.Thread || v["current"] != false {
		t.Fatalf("old hold/cause crossed the real bind_session boundary: %v %v", v, err)
	}
}

func evidenceUsageState(e *Engine, l *core.Agent) bool {
	return e.currentUsageWake(l) != nil || e.currentUsageCause(l, e.codexTurnCauses[l.ID])
}

func TestUsageCheckCannotOverrideDisabledWakePolicy(t *testing.T) {
	f := newUsageCheckFixture(t)
	f.e.SetWakePolicy(WakeNone)
	r := f.senderWakeOp(t, &core.Op{Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgRequest, Body: "policy remains authoritative"})
	if v, _ := r["queue_wake"].(core.Result); v["usage_wake"] == "check_pending" {
		t.Fatalf("disabled policy promised a background check: %v", r)
	}
	v, err := f.e.query(f.ctx, func() core.Result {
		return core.Result{"usage": f.e.currentUsageWake(f.e.state.Agents["worker"]) != nil}
	})
	if err != nil || v["usage"] != false || len(f.ipc.Inputs()) != 1 {
		t.Fatalf("usage probe bypassed operator policy: %v %v", v, err)
	}
}
