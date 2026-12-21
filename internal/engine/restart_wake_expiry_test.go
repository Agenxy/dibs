// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/antigravity"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/testcodexipc"
	"github.com/agenxy/dibs/internal/testexec"
)

type wakeRestartBoard struct {
	path string
	box  *ledger.Box
}

func TestBoardRestartRecoversUnsentWakeOnlyOnce(t *testing.T) {
	for _, route := range []string{"antigravity", "socket", "queue"} {
		t.Run(route, func(t *testing.T) {
			for _, expired := range []bool{false, true} {
				name := "pending-ask"
				if expired {
					name = "dormant-expiry"
				}
				t.Run(name, func(t *testing.T) { testBoardRestartWake(t, route, expired, true) })
			}
		})
	}
}

func TestBoardRestartRecoversAnUnconfirmedSocketWrite(t *testing.T) {
	testBoardRestartWake(t, "socket", false, false)
}

func TestBoardRestartReconnectDistinguishesUnchangedAndReplacedApps(t *testing.T) {
	for _, route := range []string{"antigravity", "reconnect-queue"} {
		t.Run(route, func(t *testing.T) {
			for _, expired := range []bool{false, true} {
				name := "pending-ask"
				if expired {
					name = "dormant-expiry"
				}
				t.Run(name, func(t *testing.T) { testRestartReconnect(t, route, expired) })
			}
		})
	}
}

func testRestartReconnect(t *testing.T, route string, expired bool) {
	t.Helper()
	const host = "wake-reconnect-fixture-host"
	b := newWakeRestartBoard(t)
	routeConfig, agent, deliveries := setupRestartWakeRoute(t, route)
	configured := func(e *Engine) { e.SetHostID(host); routeConfig(e) }
	drainQueue := func() {
		t.Helper()
		if route == "reconnect-queue" {
			path := filepath.Join(os.Getenv("CODEX_HOME"), "pending.json")
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				t.Fatal("fixture app picks up its wake:", err)
			}
		}
	}
	e, ctx, stop := b.start(t, func(e *Engine) { configured(e); e.SetWakePolicy(WakeNone) })
	observe := func(pid int, epoch string) {
		t.Helper()
		if route == "antigravity" {
			e.observeAntigravityHub(ctx, epoch)
			return
		}
		if err := e.AppReconnected(ctx, host, harnessenv.AppIncarnation{PID: pid, Start: epoch}); err != nil {
			t.Fatal("observe fixture ChatGPT app:", err)
		}
	}
	agent.Agent.HostID = host
	worker := contactReplayDo(t, e, ctx, agent)["token"].(string)
	if route == "antigravity" {
		e.BindAntigravity(ctx, worker, agent.SessionAlias)
	}
	observe(7001, "original-incarnation")
	sender := registerAgent(t, e, "sender")
	if expired {
		expiredDormantWakeRequest(t, e, ctx, sender, worker)
	} else {
		contactReplayDo(t, e, ctx, &core.Op{
			Kind: core.OpSendMessage, Token: sender, To: "worker", MsgType: core.MsgRequest, Body: "reconnect fixture request",
		})
	}
	stop()
	e, ctx, stop = b.start(t, configured)
	waitAllWakesDone(t, e)
	if got := deliveries(); got != 1 {
		t.Fatalf("setup: recovery wake count %d, want 1", got)
	}
	stop()
	drainQueue()
	e, ctx, stop = b.start(t, configured)
	waitAllWakesDone(t, e)
	before := deliveries()
	observe(7001, "original-incarnation")
	waitAllWakesDone(t, e)
	if got := deliveries(); got != before {
		t.Errorf("unchanged app added %d wake(s) after board restart", got-before)
	}
	stop()
	drainQueue()
	e, ctx, stop = b.start(t, configured)
	waitAllWakesDone(t, e)
	before = deliveries()
	observe(7002, "replacement-incarnation")
	waitAllWakesDone(t, e)
	observe(7002, "replacement-incarnation")
	waitAllWakesDone(t, e)
	stop()
	if got := deliveries(); got != before+1 {
		t.Errorf("changed app added %d wake(s) after board downtime, want one", got-before)
	}
	drainQueue()
	if err := os.Remove(filepath.Join(filepath.Dir(b.path), "wake-receipts.json")); err != nil {
		t.Fatal("remove saved wake evidence:", err)
	}
	before = deliveries()
	e, ctx, stop = b.start(t, configured)
	waitAllWakesDone(t, e)
	if got := deliveries(); got != before+1 {
		t.Fatalf("missing receipt file added %d startup wake(s), want one", got-before)
	}
	// The app may already have accepted and drained startup recovery before
	// its first incarnation observation reaches the board.
	drainQueue()
	before = deliveries()
	observe(7002, "replacement-incarnation")
	waitAllWakesDone(t, e)
	stop()
	if got := deliveries(); got != before {
		t.Errorf("first observation after startup recovery added %d wake(s)", got-before)
	}
}

func TestBoardRestartDoesNotWakeForAnExpiryAlreadyRenderedInInbox(t *testing.T) {
	b := newWakeRestartBoard(t)
	configure, agent, deliveries := setupRestartWakeRoute(t, "antigravity")
	e, ctx, stop := b.start(t, func(e *Engine) { e.SetWakePolicy(WakeNone) })
	sender := registerAgent(t, e, "sender")
	agent.Agent.HostID = e.HostID()
	worker := contactReplayDo(t, e, ctx, agent)["token"].(string)
	e.BindAntigravity(ctx, worker, agent.SessionAlias)
	serial := expiredDormantWakeRequest(t, e, ctx, sender, worker)
	assertReceipt := func() {
		t.Helper()
		inbox, err := e.Inbox(ctx, worker)
		if err != nil || !strings.Contains(fmt.Sprint(inbox["agent_updates"]), fmt.Sprintf("ack(%d)", serial)) {
			t.Fatalf("recipient's unconsumed expiry receipt disappeared: %v / %v", inbox, err)
		}
	}
	assertReceipt()
	stop()
	e, ctx, stop = b.start(t, configure)
	waitAllWakesDone(t, e)
	assertReceipt()
	stop()
	if got := deliveries(); got != 0 {
		t.Fatalf("restart woke the recipient %d time(s) for an expiry already shown", got)
	}
}

func testBoardRestartWake(t *testing.T, route string, expired, confirm bool) {
	t.Helper()
	b := newWakeRestartBoard(t)
	configure, agent, deliveries := setupRestartWakeRoute(t, route)
	e, ctx, stop := b.start(t, func(e *Engine) {
		configure(e)
		e.SetWakePolicy(WakeNone) // simulate a notification lost before reaching any route
	})
	sender := registerAgent(t, e, "sender")
	if route == "antigravity" {
		agent.Agent.HostID = e.HostID()
	}
	worker := contactReplayDo(t, e, ctx, agent)["token"].(string)
	if route == "antigravity" {
		e.BindAntigravity(ctx, worker, agent.SessionAlias)
	}
	if expired {
		expiredDormantWakeRequest(t, e, ctx, sender, worker)
	} else {
		contactReplayDo(t, e, ctx, &core.Op{
			Kind: core.OpSendMessage, Token: sender, To: "worker", MsgType: core.MsgRequest, Body: "queued fixture request",
		})
	}
	stop()
	if got := deliveries(); got != 0 {
		t.Fatalf("setup delivered %d wake(s) before restart", got)
	}
	e, ctx, stop = b.start(t, configure)
	waitAllWakesDone(t, e)
	if got := deliveries(); got != 1 {
		t.Fatalf("first restart delivered %d wakes, want one previously unsent wake", got)
	}
	if confirm && (route == "socket" || route == "queue") {
		// The receiver's start is independent evidence of presentation. The
		// socket write alone is not a receipt and must keep its fallback.
		if _, err := e.HookPoll(ctx, agent.SessionID, "UserPromptSubmit", "", true, false); err != nil {
			t.Fatal("confirm fixture socket turn:", err)
		}
	}
	if route == "queue" {
		// The fixture app has picked up the accepted item. A later LIST must
		// no longer be able to suppress the duplicate simply by seeing it.
		if err := os.Remove(filepath.Join(os.Getenv("CODEX_HOME"), "pending.json")); err != nil {
			t.Fatal("drain delivered fixture queue:", err)
		}
	}
	stop()
	e, _, stop = b.start(t, configure)
	waitAllWakesDone(t, e)
	stop()
	want := 1
	if route == "queue" {
		want = 0
	}
	if !confirm {
		want = 2
	}
	if got := deliveries(); got != want {
		t.Errorf("after second restart counted %d wake(s), want %d (confirmed=%v)", got, want, confirm)
	}
}

func setupRestartWakeRoute(t *testing.T, route string) (func(*Engine), *core.Op, func() int) {
	t.Helper()
	agent := &core.Op{
		Kind: core.OpRegister, Name: "worker", SessionID: contThread, AgentKind: core.KindPersistent,
		Agent: &core.AgentInfo{CWD: t.TempDir()},
	}
	configure := func(*Engine) {}
	switch route {
	case "antigravity":
		const conversation = "01a10520-0000-7000-8000-000000000007"
		agent.SessionID, agent.SessionAlias = conversation, conversation
		agent.Agent.Harness = antigravity.Harness
		var submissions atomic.Int32
		previousWatch := watchAntigravityHub
		watchAntigravityHub = func(ctx context.Context, _ func(string)) error { <-ctx.Done(); return nil }
		t.Cleanup(func() { watchAntigravityHub = previousWatch })
		previous := prepareAntigravity
		prepareAntigravity = func(context.Context, string, string) (func(context.Context, string) error, error) {
			return func(context.Context, string) error { submissions.Add(1); return nil }, nil
		}
		t.Cleanup(func() { prepareAntigravity = previous })
		return configure, agent, func() int { return int(submissions.Load()) }
	case "socket":
		listener, session := listeningSession(t)
		agent.SessionID, agent.Agent.Harness, agent.Agent.CWD = session, "Claude Code", "/w"
		var writes int
		return configure, agent, func() int {
			t.Helper()
			if err := listener.(*net.UnixListener).SetDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
				t.Fatal(err)
			}
			for readAll(t, listener) != "" {
				writes++
			}
			return writes
		}
	case "queue", "reconnect-queue":
		(&fakeApp{holds: true}).install(t)
		home := t.TempDir()
		if route == "reconnect-queue" {
			testcodexipc.Start(t, "no-owner", nil)
			home = os.Getenv("CODEX_HOME")
			agent.SessionID, agent.Agent.Surface = testcodexipc.Thread, harnessenv.ChatGPTApp
		} else {
			t.Setenv("CODEX_HOME", home)
		}
		binary := filepath.Join(t.TempDir(), "codex")
		if out, err := exec.Command("go", "build", "-o", binary, "../wakeexec/testdata/codexqueue").CombinedOutput(); err != nil {
			t.Fatalf("build queue fixture: %v / %s", err, out)
		}
		testexec.PrepareExecutable(t, exec.Command(binary, "--version"))
		agent.Agent.Harness = "Codex"
		configure = func(e *Engine) {
			e.SetWakeCommands(map[string]WakeCommand{"codex": {Argv: []string{
				binary, "queue", "--thread", "{thread}", "--message", "{message}",
			}}})
		}
		return configure, agent, func() int {
			t.Helper()
			raw, err := os.ReadFile(filepath.Join(home, "pending.json"))
			if os.IsNotExist(err) {
				return 0
			}
			var items []any
			if err != nil || json.Unmarshal(raw, &items) != nil {
				t.Fatalf("read fixture queue: %s / %v", raw, err)
			}
			return len(items)
		}
	}
	t.Fatalf("unknown wake route %q", route)
	return nil, nil, nil
}

func newWakeRestartBoard(t *testing.T) wakeRestartBoard {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("DIBS_DIR", dir)
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	return wakeRestartBoard{path: filepath.Join(dir, "ledger.jsonl"), box: box}
}

func (b wakeRestartBoard) start(t *testing.T, configure func(*Engine)) (*Engine, context.Context, func()) {
	t.Helper()
	const node = "wake-restart-fixture"
	disk, err := ledger.Open(b.path, node, b.box)
	if err != nil {
		t.Fatal(err)
	}
	st := core.NewState(node, core.DefaultLimits())
	var events []core.Event
	disk.OnEvents = func(batch []core.Event) { events = append(events, batch...) }
	if _, err := disk.Replay(st); err != nil {
		_ = disk.Close()
		t.Fatal(err)
	}
	e := New(st, disk, deadProber{}, events)
	e.SetHumanNotifier(noContactDesktop{})
	e.SetRestartWakeFile(filepath.Join(filepath.Dir(b.path), "wake-receipts.json"))
	if configure != nil {
		configure(e)
	}
	ctx, cancel := context.WithCancel(t.Context())
	go e.Run(ctx)
	stop := sync.OnceFunc(func() {
		cancel()
		<-e.Done()
		if err := disk.Close(); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(stop)
	if _, err := e.Board(ctx); err != nil {
		t.Fatal("board did not finish boot:", err)
	}
	return e, ctx, stop
}

func expiredDormantWakeRequest(t *testing.T, e *Engine, ctx context.Context, sender, worker string) uint64 {
	t.Helper()
	serial := contactReplayDo(t, e, ctx, &core.Op{
		Kind: core.OpSendMessage, Token: sender, To: "worker", MsgType: core.MsgRequest,
		DeadlineSec: 60, Body: "fixture request awaiting a reply",
	})["msg_serial"].(uint64)
	if _, err := e.Inbox(ctx, worker); err != nil {
		t.Fatal("deliver request:", err)
	}
	contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpSweep, DeadAgents: []string{"worker"}})
	result, err := e.query(ctx, func() core.Result {
		m := e.state.Messages[serial]
		_, err := e.applyAndLedger(&core.Op{Kind: core.OpSweep}, m.Deadline.Add(time.Millisecond))
		return core.Result{"error": err, "state": m.State, "owed": m.ExpiryReceiptOwed()}
	})
	if err != nil || result["error"] != nil || result["state"] != core.MsgStateExpiredDormant || result["owed"] != true {
		t.Fatalf("fixture did not create a shown dormant expiry: %v / %v", result, err)
	}
	return serial
}

func TestDormantExpiryAckClearsReceiptAcrossRestart(t *testing.T) {
	b := newWakeRestartBoard(t)
	quiet := func(e *Engine) { e.SetWakePolicy(WakeNone) }
	e, ctx, stop := b.start(t, quiet)
	sender := registerAgent(t, e, "sender")
	worker := contactReplayDo(t, e, ctx, &core.Op{
		Kind: core.OpRegister, Name: "worker", AgentKind: core.KindPersistent,
	})["token"].(string)
	serial := expiredDormantWakeRequest(t, e, ctx, sender, worker)
	stop()
	e, ctx, stop = b.start(t, quiet)
	assertInbox := func(want bool) {
		t.Helper()
		inbox, err := e.Inbox(ctx, worker)
		if err != nil {
			t.Fatal(err)
		}
		hasMail := slices.ContainsFunc(inbox["messages"].([]*core.Message), func(m *core.Message) bool { return m.Serial == serial })
		hasUpdate := strings.Contains(fmt.Sprint(inbox["agent_updates"]), fmt.Sprintf("ack(%d)", serial))
		if hasMail != want || hasUpdate != want {
			t.Errorf("expiry %d present in inbox=%t updates=%t, want %t", serial, hasMail, hasUpdate, want)
		}
	}
	assertInbox(true)
	ack := contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpAckMessage, Token: worker, MsgSerial: serial})
	if ack["state"] != core.MsgStateExpiredDormant || ack["consumed"] != true {
		t.Errorf("ack did not consume dormant expiry: %v", ack)
	}
	assertInbox(false)
	if again := contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpAckMessage, Token: worker, MsgSerial: serial}); again["consumed"] != true {
		t.Errorf("repeated recipient ack did not report consumption: %v", again)
	}
	stop()
	e, ctx, _ = b.start(t, quiet)
	assertInbox(false)
}

func TestRestartWakeReceiptCannotCoverAnotherSessionOrMailbox(t *testing.T) {
	now := time.Now()
	state := core.NewState("fixture", core.DefaultLimits())
	apply := func(op *core.Op) core.Result {
		t.Helper()
		result, _, err := state.Apply(op, now)
		if err != nil {
			t.Fatalf("setup %s: %v", op.Kind, err)
		}
		return result
	}
	apply(&core.Op{
		Kind: core.OpRegister, Name: "worker", NewToken: "worker-token", SessionID: testcodexipc.Thread,
		Agent: &core.AgentInfo{Harness: "Codex", Surface: harnessenv.ChatGPTApp, HostID: "joined"},
	})
	sender := apply(&core.Op{Kind: core.OpRegister, Name: "sender", NewToken: "sender-token"})["token"].(string)
	serial := apply(&core.Op{
		Kind: core.OpSendMessage, Token: sender, To: "worker",
		MsgType: core.MsgQuestion, Body: "still needs an answer",
	})["msg_serial"].(uint64)
	e := New(state, &memLedger{}, deadProber{})
	worker := state.Agents["worker"]
	key := "mail:" + noticeKey(worker.ID, serial)
	fence := restartWakeFence{Created: worker.CreatedSerial, Session: socketSessionKey(worker)}
	for _, tc := range []struct {
		name  string
		fence restartWakeFence
		want  bool
	}{
		{"matching", fence, false},
		{"other session", restartWakeFence{Created: fence.Created, Session: "joined\x00previous-session"}, true},
		{"previous mailbox", restartWakeFence{Created: fence.Created + 1, Session: fence.Session}, true},
		{"unconfirmed", restartWakeFence{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e.restartWakes.items = map[string]restartWakeFence{key: tc.fence}
			if got := e.restartWakeOwed(worker, now); got != tc.want {
				t.Fatalf("wake owed=%v, want %v for %s", got, tc.want, tc.name)
			}
		})
	}
}
