// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// ARCHIVED BY A TIMER IS NOT THE SAME AS SIGNED OFF, and the wake path treated
// them as one thing.
//
// maybeWake asked Gone(), which is Closed || Archived, and the comment above it
// argues only the Closed half: waking a signed-off persistent identity resumes
// it through the nonce path and brings it back ACTIVE, defeating the finality
// sign_off promises. That is right, and none of it is true of Archived, which
// nobody chose. Archived is what the sweep does to an agent that stopped
// talking, and on the shipped defaults it does it to an EPHEMERAL agent after
// AgentTTL + StaleGrace: five minutes plus thirty.
//
// So an ordinary agent doing ordinary work between two coordination calls
// became unwakeable thirty-five minutes later, while its mail sat in the
// ledger and its nonce index entry sat in state for another seven days,
// recoverable the whole time (core.TestAnArchivedAgentComesBackWithItsNonce...
// pins that recovery). Recoverable and unreachable: the one combination that
// makes the recovery useless, because nothing tells the agent to come back.
//
// The board's whole promise is reaching an agent that is not running. A timer
// that silently withdraws it is the promise expiring, not the agent.
func TestAnAgentArchivedByRetentionIsStillWoken(t *testing.T) {
	// Replace the app before starting any delivery, and restore it only after
	// the command and writer are joined. No real operator thread is inspected.
	(&fakeApp{holds: true}).install(t)
	st := core.NewState("t", core.DefaultLimits())
	l := bridgeAgent("swept", "Codex", "019ffe52-0eaf-7f60-81cc-6ab1298d76ec")
	l.Status = core.StatusArchived
	l.ArchivedAt = time.Now().Add(-time.Hour)
	l.StaleReason = "idle_no_activity"
	l.Token = ""
	l.LastCoordination = time.Now().Add(-2 * time.Hour)
	st.Agents["swept"] = l
	if _, _, err := st.Apply(&core.Op{
		Kind: core.OpRegister, Name: "asker", NewToken: "asker-token", Nonce: "asker-nonce",
	}, time.Now()); err != nil {
		t.Fatalf("register sender setup: %v", err)
	}
	e := New(st, &memLedger{}, deadProber{})
	stopWakeTimersOnCleanup(t, e)
	out := filepath.Join(t.TempDir(), "deliveries")
	e.SetWakeCommands(map[string]WakeCommand{"codex": {
		Argv: []string{os.Args[0], "-test.run=^TestSuccessfulWakeCommandHelper$", "--", out},
	}})
	ctx, cancel := context.WithCancel(context.Background())
	joined := make(chan struct{})
	go func() { e.Run(ctx); close(joined) }()
	t.Cleanup(func() {
		waitWakeDone(t, e, "swept")
		cancel()
		<-joined
	})
	// Actual publication after boot: preloading the mail also starts a boot
	// wake, so a second fabricated maybeWake races that delivery's settlement.
	// The old assertion read last, an attempt-generation stamp that is cleared
	// during a recheck; its absence never proved the command discarded mail.
	if _, err := e.Do(ctx, &core.Op{
		Kind: core.OpSendMessage, Token: "asker-token", To: "swept",
		MsgType: core.MsgQuestion, Body: "retention wake fixture",
	}); err != nil {
		t.Fatalf("pending question setup: %v", err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		r, err := e.query(ctx, func() core.Result {
			e.wakers.mu.Lock()
			defer e.wakers.mu.Unlock()
			return core.Result{"running": e.wakers.running["swept"]}
		})
		if err != nil {
			t.Fatal("observing delivery settlement:", err)
		}
		b, err := os.ReadFile(out)
		if err == nil && string(b) == "x" && r["running"] == false {
			return // actual child receipt, and its exit/logging already settled
		}
		if err != nil && !os.IsNotExist(err) {
			t.Fatal("reading delivery receipt:", err)
		}
		<-time.After(5 * time.Millisecond)
	}
	t.Fatal("the archived agent's real question did not reach the wake command")
}

// awaitWakeDone waits for the goroutine maybeWake started to finish.
//
// Not tidiness: that goroutine logs, and a test which returns while it is still
// running hands a live writer to whatever global slog handler the next test
// installs. wakers.running is cleared by wakeExited, which runs AFTER the
// command and after its log line, so this is the one signal that covers both.
//
// Requires an engine with a running loop; see the note in the caller.
func awaitWakeDone(t *testing.T, e *Engine, agent string) {
	t.Helper()
	// SEEN RUNNING FIRST, because "not running" is equally true of a wake that
	// never started, and a waiter that returns on its first poll waits for
	// nothing while reading exactly like a waiter that works. wakeFor sets this
	// SYNCHRONOUSLY, inside maybeWake and before the goroutine, so by the time
	// the caller reaches here it is true or there was no wake at all: no race,
	// no sleep, and a real assertion rather than a hopeful one.
	//
	// The first version of this checked wakers.attempts instead and hung, which
	// is how the decoration was caught: a successful wake CLEARS its attempt
	// count, so the condition could never hold. Five clean -race runs had
	// already been collected with the version before that, which returned
	// immediately and proved nothing.
	e.wakers.mu.Lock()
	started := e.wakers.running[agent]
	e.wakers.mu.Unlock()
	if !started {
		t.Fatalf("no wake is running for %s, so there is nothing to wait for and "+
			"this helper is measuring nothing", agent)
	}
	waitWakeDone(t, e, agent)
}

// The caller has already observed scheduling; completion may precede this
// wait when the command is fast. It still waits for the logging goroutine.
func waitWakeDone(t *testing.T, e *Engine, agent string) {
	t.Helper()
	// A BOUNDED WAIT, not a sleep, because the exit has no channel to offer: it
	// is a map entry cleared on the writer loop by wakeExited, which runs after
	// the command AND after its log line, so it covers both. The deadline is the
	// assertion; the tick is only how often the question is asked. Same shape as
	// the socket-wake waits elsewhere in this package.
	deadline := time.After(10 * time.Second)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		e.wakers.mu.Lock()
		running := e.wakers.running[agent]
		e.wakers.mu.Unlock()
		if !running {
			return
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatalf("the wake started for %s never finished, so this test would "+
				"leak a goroutine that logs into the next test's handler", agent)
		}
	}
}

// The other half, which must not move. sign_off is final and says so.
func TestAnAgentThatSignedOffIsStillNotWoken(t *testing.T) {
	st := core.NewState("t", core.DefaultLimits())
	e := New(st, &memLedger{}, nil)
	e.SetWakeCommands(map[string]WakeCommand{
		"codex": {Argv: []string{"echo", "{thread}"}, Cooldown: time.Minute},
	})
	l := bridgeAgent("finished", "Codex", "019ffe52-0eaf-7f60-81cc-6ab1298d76ec")
	l.Status = core.StatusClosed
	l.LastCoordination = time.Now().Add(-2 * time.Hour)
	st.Agents = map[string]*core.Agent{"finished": l}

	e.maybeWake(core.Event{
		Type: "message.sent", To: "finished",
		Data: map[string]any{"msg_type": core.MsgQuestion},
	})
	if e.wakeSpent("finished") {
		t.Error("started a process for an agent that deliberately signed off: " +
			"resuming it would bring the identity back active, which is exactly " +
			"the finality sign_off promises")
	}
}

// And the sender of mail to an archived agent nothing can wake is told so.
//
// PullOnlyNote returned "" on Gone(), so the one recipient state that most
// needs the warning produced none: an archived agent's harness session has
// ended, so the socket route is not a rescue, and without a [wake.exec] entry
// and a thread id there is no route at all. The sender saw a bare ok and a
// deadline it had no way to know was hopeless.
func TestTheSenderIsWarnedAboutAnArchivedAgentNothingCanWake(t *testing.T) {
	st := core.NewState("t", core.DefaultLimits())
	e := New(st, &memLedger{}, nil)
	// No wake commands configured at all: nothing on this board can start it.
	l := bridgeAgent("swept", "Codex", "019ffe52-0eaf-7f60-81cc-6ab1298d76ec")
	l.Status = core.StatusArchived
	l.ArchivedAt = time.Now().Add(-time.Hour)
	l.StaleReason = "idle_no_activity"
	st.Agents = map[string]*core.Agent{"swept": l}

	note := e.PullOnlyNote(l)
	if note == "" {
		t.Fatal("no note for an archived recipient nothing can wake: the sender is " +
			"left believing the message will be seen when the agent next wakes, and " +
			"nothing is going to wake it")
	}
	if !strings.Contains(note, string(core.StatusArchived)) {
		t.Errorf("the note does not say what state the recipient is in:\n  %s", note)
	}
	if !strings.Contains(note, "Nothing will start it") {
		t.Errorf("the note does not say plainly that nothing will start it, which is "+
			"the whole point of saying anything:\n  %s", note)
	}
}

// An archived agent still holding blocking mail is retried at boot.
//
// The deferred wake is a timer and a restart loses it, which is what
// rearmDeferredWakes exists for. It asked Gone() too, so the agents most likely
// to be sitting on stranded mail (the ones swept while nobody was looking)
// were the ones it skipped.
func TestBootRearmsTheWakeForArchivedAgentsHoldingMail(t *testing.T) {
	st := core.NewState("t", core.DefaultLimits())
	e := New(st, &memLedger{}, nil)
	l := bridgeAgent("swept", "Codex", "019ffe52-0eaf-7f60-81cc-6ab1298d76ec")
	l.Status = core.StatusArchived
	l.ArchivedAt = time.Now().Add(-time.Hour)
	l.StaleReason = "idle_no_activity"
	st.Agents = map[string]*core.Agent{"swept": l}
	st.Messages = map[uint64]*core.Message{
		1: {Serial: 1, To: "swept", From: "peer", Type: core.MsgQuestion, State: core.MsgStatePending},
	}

	if n := e.rearmDeferredWakes(); n != 1 {
		t.Errorf("rearmDeferredWakes armed %d retries, want 1: the archived agent "+
			"is holding a question nobody will ever wake it for", n)
	}
	e.wakers.mu.Lock()
	defer e.wakers.mu.Unlock()
	for a := range e.wakers.deferred {
		e.wakers.deferred[a].Stop()
	}
}

// waitAllWakesDone drains every wake a test may still owe, for any agent: a
// test's last action can start a wake for an agent it never names (a recipient
// reading its mail wakes the SENDER), and a wake can still be pending in its
// arrival batch, which launches it after the running set looked empty.
func waitAllWakesDone(t *testing.T, e *Engine) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		got, err := e.query(context.Background(), func() core.Result {
			e.wakers.mu.Lock()
			defer e.wakers.mu.Unlock()
			busy := len(e.wakeBursts)
			for _, running := range e.wakers.running {
				if running {
					busy++
				}
			}
			return core.Result{"busy": busy}
		})
		if err != nil {
			t.Fatalf("draining wakes: %v", err)
		}
		if got["busy"] == 0 {
			return
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatalf("wakes still pending at teardown: %v", got)
		}
	}
}
