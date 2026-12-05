// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/testcodexipc"
	"github.com/agenxy/dibs/internal/testexec"
)

func TestSenderSeesTurnStartFromTheRecipientsRollout(t *testing.T) {
	f := newAcceptedContactFixture(t)
	dir := filepath.Join(os.Getenv("CODEX_HOME"), "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-sender-test-"+testcodexipc.Thread+".jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	write := json.NewEncoder(file)
	if err := write.Encode(map[string]any{"type": "session_meta", "payload": map[string]string{"id": testcodexipc.Thread}}); err != nil {
		t.Fatal(err)
	}
	prior := time.Now().UTC().Add(-time.Hour)
	if err := write.Encode(map[string]any{
		"type": "event_msg", "timestamp": prior,
		"payload": map[string]string{"type": "task_started", "turn_id": "earlier-turn"},
	}); err != nil {
		t.Fatal(err)
	}
	id, accepted := f.send(t, core.MsgRequest, 1)
	// Seeing the initial snapshot proves the watcher is attached before the
	// append. The later receipt must arrive through the filesystem event.
	waitSenderWakeUpdate(t, f, "queued behind a running turn since "+prior.Format(time.RFC3339Nano))
	started := time.Now().UTC()
	if !started.After(accepted) {
		t.Fatal("setup: start must follow the acceptance")
	}
	if err := write.Encode(map[string]any{
		"type": "event_msg", "timestamp": started,
		"payload": map[string]string{"type": "task_started", "turn_id": "new-turn"},
	}); err != nil {
		t.Fatal(err)
	}
	needle := fmt.Sprintf("Message #%d: turn started at %s", id, started.Format(time.RFC3339Nano))
	waitSenderWakeUpdate(t, f, needle)
	res, err := f.e.Do(f.ctx, &core.Op{Kind: core.OpAckBoard, Token: f.sender, MailboxPage: true})
	if err != nil || !strings.Contains(fmt.Sprint(res["agent_updates"]), needle) {
		t.Fatalf("sender check_in lost wake receipt: %v / %v", res, err)
	}
}

func TestSenderWakeDefersHumanContactDuringFreshTurn(t *testing.T) {
	t.Run("accepted", func(t *testing.T) { verifyFreshTurnDefersContact(t, false) })
	t.Run("held", func(t *testing.T) { verifyFreshTurnDefersContact(t, true) })
}

func verifyFreshTurnDefersContact(t *testing.T, held bool) {
	t.Helper()
	f := newAcceptedContactFixture(t)
	id, _ := f.send(t, core.MsgRequest, 1)
	watch := stopSenderWakeWatcher(t, f)
	dir := filepath.Join(os.Getenv("CODEX_HOME"), "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	started := now.Add(-4 * time.Hour)
	path := filepath.Join(dir, "rollout-contact-"+testcodexipc.Thread+".jsonl")
	rollout := fmt.Sprintf("{\"type\":\"session_meta\",\"payload\":{\"id\":%q}}\n"+
		"{\"type\":\"event_msg\",\"timestamp\":%q,\"payload\":{\"type\":\"task_started\",\"turn_id\":\"earlier-turn\"}}\n",
		testcodexipc.Thread, started.Format(time.RFC3339Nano))
	if err := os.WriteFile(path, []byte(rollout), 0o600); err != nil {
		t.Fatal(err)
	}
	turn := harnessenv.ReadWakeTurn(testcodexipc.Thread, time.Now())
	f.e.observeSenderWake(f.ctx, "worker", watch, turn)
	want := "queued behind a running turn since " + started.Format(time.RFC3339Nano)
	check, err := f.e.query(f.ctx, func() core.Result {
		sender := f.e.state.AgentByToken(f.sender)
		return core.Result{"updates": f.e.pendingNotices(sender.ID)}
	})
	if err != nil || !strings.Contains(fmt.Sprint(check["updates"]), want) {
		t.Fatalf("fresh turn did not project %q: %v / %v", want, check, err)
	}
	setup, err := f.e.query(f.ctx, func() core.Result {
		// The app turn above is fresh. Backdate only the already accepted
		// receipt to put ordinary human escalation past its existing bound.
		if held {
			w := f.e.nativeTurnWatches["worker"]
			if w.turns[1].ID == "" {
				return core.Result{"missing_native_receipt": true}
			}
			w.reason, w.heldAt = core.ContactTurnsEnded, f.e.state.Serial
			delete(f.e.acceptedContacts, "worker")
			f.e.considerHeldTurnContact(f.e.state.Agents["worker"], &w, w.reason, time.Now())
			f.e.nativeTurnWatches["worker"] = w
			return nil
		}
		f.e.acceptedContacts["worker"].items[id] = now.Add(-acceptedContactTestBound - time.Second)
		return nil
	})
	if err != nil || setup["missing_native_receipt"] == true {
		t.Fatalf("setup could not establish the native receipt: %v / %v", setup, err)
	}
	if got := f.sweep(t, time.Now(), id); got["contacts"] != 0 || got["pending"] != true || got["consumed"] != false {
		t.Fatalf("fresh ongoing turn raised a human contact or changed mail: %v", got)
	}
	if got := f.sweep(t, time.Now().Add(3*time.Minute), id); got["contacts"] != 1 {
		t.Fatalf("stale activity suppressed the next eligible contact: %v", got)
	}
}

func stopSenderWakeWatcher(t *testing.T, f *acceptedContactFixture) *senderWakeWatch {
	t.Helper()
	var watch *senderWakeWatch
	_, err := f.e.query(f.ctx, func() core.Result {
		watch = f.e.senderWakeWatches["worker"]
		if watch != nil && watch.cancel != nil {
			watch.cancel()
		}
		return nil
	})
	if err != nil || watch == nil {
		t.Fatalf("setup did not establish a sender wake watch: %v", err)
	}
	// Wait for the observer to finish so an in-flight initial snapshot cannot
	// overwrite the observation supplied by the contact test.
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		res, err := f.e.query(ctx, func() core.Result { return core.Result{"stopped": watch.cancel == nil} })
		if err != nil {
			t.Fatalf("sender wake watcher did not stop: %v", err)
		}
		if res["stopped"] == true {
			return watch
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatalf("sender wake watcher did not stop: %v", ctx.Err())
		}
	}
}

func waitSenderWakeUpdate(t *testing.T, f *acceptedContactFixture, needle string) {
	t.Helper()
	tick := time.NewTicker(15 * time.Millisecond)
	defer tick.Stop()
	timeout := time.NewTimer(15 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case <-tick.C:
			view, err := f.e.query(f.ctx, func() core.Result {
				sender := f.e.state.AgentByToken(f.sender)
				return core.Result{"updates": f.e.pendingNotices(sender.ID)}
			})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(fmt.Sprint(view["updates"]), needle) {
				return
			}
		case <-timeout.C:
			t.Fatalf("recipient rollout changed after an accepted delivery, but the sender never saw %q", needle)
		}
	}
}

func TestSenderWakeAlertNeedsIdleAndTheSamePendingItem(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "codex")
	if out, err := exec.Command("go", "build", "-o", binary, "../wakeexec/testdata/codexqueue").CombinedOutput(); err != nil {
		t.Fatalf("setup queue binary: %v: %s", err, out)
	}
	testexec.PrepareExecutable(t, exec.Command(binary, "--version"))
	ipc := testcodexipc.Start(t, "no-owner", nil)
	t.Setenv("DIBS_DIR", t.TempDir())
	e, ctx, worker, _ := nativeAppEngine(t)
	const session = "delay-sender-session"
	reg, err := e.Do(ctx, &core.Op{Kind: core.OpRegister, Name: "delay-sender", SessionID: session})
	if err != nil {
		t.Fatal(err)
	}
	sender := reg["token"].(string)
	e.SetWakeCommands(map[string]WakeCommand{"codex": {Argv: []string{
		binary, "queue", "--thread", "{thread}", "--message", "{message}",
	}}})
	previous := shower
	shower = &harnessenv.Shower{Holds: func(string) bool { return true }}
	t.Cleanup(func() { waitWakeDone(t, e, "worker"); shower = previous })
	_, err = e.query(ctx, func() core.Result {
		e.SetSenderWakeAlertAfter(time.Millisecond)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(os.Getenv("CODEX_HOME"), "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-delay-"+testcodexipc.Thread+".jsonl")
	turnStarted := time.Now().UTC().Add(-time.Hour)
	rollout := fmt.Sprintf("{\"type\":\"session_meta\",\"payload\":{\"id\":%q}}\n"+
		"{\"type\":\"event_msg\",\"timestamp\":%q,\"payload\":{\"type\":\"task_started\",\"turn_id\":\"old-turn\"}}\n",
		testcodexipc.Thread, turnStarted.Format(time.RFC3339Nano))
	if err := os.WriteFile(path, []byte(rollout), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := e.Do(ctx, &core.Op{
		Kind: core.OpSendMessage, Token: sender, To: "worker", MsgType: core.MsgRequest, Body: "fixture request",
	})
	if err != nil || result["msg_serial"] == nil {
		t.Fatalf("setup send: %v / %v", result, err)
	}
	waitWakeDone(t, e, "worker")
	r, err := e.query(ctx, func() core.Result {
		return e.queueWakeView(e.state.Agents["worker"], time.Now())
	})
	if err != nil || len(ipc.Inputs()) != 0 || r["admission"] != "accepted" {
		t.Fatalf("setup did not enter queue route: %v / %v", r, err)
	}
	f := &acceptedContactFixture{e, ctx, ipc, worker, sender}
	waitSenderWakeUpdate(t, f, "queued behind a running turn since "+turnStarted.Format(time.RFC3339Nano))
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fmt.Fprintf(file, "{\"type\":\"event_msg\",\"timestamp\":%q,"+
		"\"payload\":{\"type\":\"task_complete\",\"turn_id\":\"old-turn\"}}\n", time.Now().UTC().Format(time.RFC3339Nano))
	if closeErr := file.Close(); err != nil || closeErr != nil {
		t.Fatalf("fixture failed to complete the turn: %v / %v", err, closeErr)
	}
	needle := fmt.Sprintf("Message #%v: not started after 1ms", result["msg_serial"])
	waitSenderWakeUpdate(t, f, needle)
	first, err := e.HookPoll(ctx, session, "Stop", "", false, false)
	if err != nil || first["decision"] != "block" || !strings.Contains(fmt.Sprint(first["reason"]), needle) {
		t.Fatalf("Stop did not deliver the new delay: %v / %v", first, err)
	}
	if _, err := e.query(ctx, func() core.Result {
		key := noticeKey("delay-sender", result["msg_serial"].(uint64))
		e.noticePresented[key] = time.Now().Add(-AnnounceRetry - time.Second)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	second, err := e.HookPoll(ctx, session, "Stop", "", false, false)
	if err != nil || second["decision"] == "block" {
		t.Fatalf("Stop blocked again for the same update: %v / %v", second, err)
	}
	inbox, err := e.Inbox(ctx, sender)
	if err != nil || strings.Contains(fmt.Sprint(inbox["agent_updates"]), needle) {
		t.Fatalf("inbox repeated the delivered wake delay: %v / %v", inbox, err)
	}
}
