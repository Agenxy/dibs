// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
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

func TestAbortedCodexWakeReadmitsCurrentMailOnceAndRaisesContact(t *testing.T) {
	f, binary := newAbortedQueueEngine(t)
	e, ctx, sender := f.e, f.ctx, f.sender
	seedAbortedQueue(t, e, binary)
	home := os.Getenv("CODEX_HOME")
	queueSize := func() int {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(home, "pending.json"))
		if err != nil {
			t.Fatal(err)
		}
		var rows []json.RawMessage
		if err := json.Unmarshal(data, &rows); err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}
	if n := queueSize(); n != 1 {
		t.Fatalf("expected one stranded input at setup, got %d", n)
	}
	send := func() uint64 {
		t.Helper()
		res, err := e.Do(ctx, &core.Op{
			Kind: core.OpSendMessage, Token: sender, To: "worker",
			MsgType: core.MsgNotify, RequestPriority: "high", Body: "new eligible mail",
		})
		if err != nil || res["error"] != nil || res["msg_serial"] == nil {
			t.Fatalf("send new high-priority mail: %v / %v", res, err)
		}
		waitWakeDone(t, e, "worker")
		return res["msg_serial"].(uint64)
	}
	serial := send()
	if n := queueSize(); n != 2 {
		t.Fatalf("wake after the interrupted turn should admit one new input, got %d queue items", n)
	}
	send()
	if n := queueSize(); n != 2 {
		t.Fatalf("a later send repeated the recovery enqueue: %d queue items", n)
	}
	if _, err := e.query(ctx, func() core.Result {
		e.reconsiderQueuedOpenContacts(time.Now().Add(harnessenv.AppOpenRetryAfter + time.Second))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	awaitQueuedContactProbe(t, e)
	res, err := e.query(ctx, func() core.Result {
		m := e.state.Messages[serial]
		c := e.state.Contacts[m.ContactEscalatedAt]
		if c == nil {
			return nil
		}
		return core.Result{"reason": c.Reason, "state": m.State, "consumed": m.Consumed}
	})
	if err != nil || res["reason"] != core.ContactQueueInterrupted || res["state"] != core.MsgStatePending ||
		res["consumed"] != false {
		t.Fatalf("failed replacement did not escalate against the newer unread mail: %v / %v", res, err)
	}
	// Losing the replacement from the app queue does not erase the attempt.
	queue := filepath.Join(home, "pending.json")
	data, err := os.ReadFile(queue)
	if err != nil {
		t.Fatal(err)
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(data, &rows); err != nil || len(rows) != 2 {
		t.Fatalf("read the retained item and its replacement: %v / %s", err, data)
	}
	if err := os.WriteFile(queue, append(append([]byte{'['}, rows[0]...), ']'), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "sessions", "rollout-aborted-"+testcodexipc.Thread+".jsonl")
	rollout, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	start := fmt.Appendf(rollout, `{"type":"event_msg","timestamp":%q,"payload":{"type":"task_started","turn_id":"later-turn"}}`+"\n",
		time.Now().UTC().Format(time.RFC3339Nano))
	if err := os.WriteFile(path, start, 0o600); err != nil {
		t.Fatal(err)
	}
	send()
	if n := queueSize(); n != 1 {
		t.Fatalf("disappearance of the replacement rearmed the same interruption: %d queue items", n)
	}
	res, err = e.query(ctx, func() core.Result {
		e.wakers.mu.Lock()
		defer e.wakers.mu.Unlock()
		return core.Result{"recovering": e.wakers.queueObserved["worker"].observation.Recovery}
	})
	if err != nil || res["recovering"] != true {
		t.Fatalf("a later turn hid the stranded older item: %v / %v", res, err)
	}
}

func TestAbortedCodexWakeAlertsCoordinatorForOwedWorkWithoutUnreadMail(t *testing.T) {
	f, binary := newAbortedQueueEngine(t)
	e, ctx := f.e, f.ctx
	coordinator := f.coordinator(t)
	owed := f.stalledTestRequest(t, "approve")
	question := contactReplayDo(t, e, ctx, &core.Op{
		Kind: core.OpSendMessage, Token: f.worker, To: "sender", MsgType: core.MsgQuestion, Body: "question",
	})["msg_serial"].(uint64)
	seedAbortedQueue(t, e, binary)
	answered := contactReplayDo(t, e, ctx, &core.Op{
		Kind: core.OpRespond, Token: f.sender, MsgSerial: question, Disposition: "answer", Body: "answer",
	})
	if answered["state"] != core.MsgStateAnswered {
		t.Fatalf("setup: the wake carrier is not answered: %v", answered)
	}
	waitWakeDone(t, e, "worker")
	if _, err := e.query(ctx, func() core.Result {
		e.reconsiderQueuedOpenContacts(time.Now().Add(workingWithin + time.Minute))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	awaitQueuedContactProbe(t, e)
	mail := f.stalledTestReadNotice(t, coordinator)
	if !strings.Contains(mail.Body, interruptedQueueHint) || strings.Contains(mail.Body, "codex-hooks") ||
		!strings.Contains(mail.Body, fmt.Sprintf("request %d", owed)) {
		t.Fatalf("wrong guidance for stalled approved work: %q", mail.Body)
	}
	diag, err := e.DiagnoseWake(ctx, coordinator, "worker")
	if err != nil {
		t.Fatal(err)
	}
	queue, _ := diag["last_queue_observation"].(core.Result)
	if queue["hint"] != interruptedQueueHint {
		t.Fatalf("diagnose_wake lost the interruption evidence: %v", queue)
	}
}

func newAbortedQueueEngine(t *testing.T) (stalledWorkFixture, string) {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "codex")
	if out, err := exec.Command("go", "build", "-o", binary, "../wakeexec/testdata/codexqueue").CombinedOutput(); err != nil {
		t.Fatalf("build queue fixture: %v: %s", err, out)
	}
	testexec.PrepareExecutable(t, exec.Command(binary, "--version"))
	t.Setenv("DIBS_DIR", t.TempDir())
	testcodexipc.Start(t, "no-owner", nil)
	e, ctx, worker, sender := nativeAppEngine(t)
	e.SetHumanNotifier(noContactDesktop{})
	e.SetWakeCommands(nil)
	previous := shower
	shower = &harnessenv.Shower{
		Holds: func(string) bool { t.Error("interrupted queue recovery attempted app navigation"); return false },
		Open:  func([]string) error { t.Error("interrupted queue recovery opened the app thread"); return nil },
	}
	t.Cleanup(func() { shower = previous })
	return stalledWorkFixture{e: e, ctx: ctx, worker: worker, sender: sender}, binary
}

func seedAbortedQueue(t *testing.T, e *Engine, binary string) {
	t.Helper()
	home := os.Getenv("CODEX_HOME")
	thread := testcodexipc.Thread
	before := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	notice := "Dibs: answered notice issued at " + before.Format(time.RFC3339) + ". It may already be handled."
	if out, err := exec.Command(binary, "queue", "--thread", thread, "--message", notice).CombinedOutput(); err != nil {
		t.Fatalf("seed the completed-mail wake in the queue: %v: %s", err, out)
	}
	rollouts := filepath.Join(home, "sessions")
	if err := os.MkdirAll(rollouts, 0o700); err != nil {
		t.Fatal(err)
	}
	rollout := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q}}`+"\n"+
		`{"type":"event_msg","timestamp":%q,"payload":{"type":"turn_aborted","turn_id":"interrupted-turn","reason":"interrupted"}}`+"\n",
		thread, before.Add(time.Minute).Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(rollouts, "rollout-aborted-"+thread+".jsonl"), []byte(rollout), 0o600); err != nil {
		t.Fatal(err)
	}
	e.SetWakeCommands(map[string]WakeCommand{"codex": {Argv: []string{
		binary, "queue", "--thread", "{thread}", "--message", "{message}",
	}}})
}
