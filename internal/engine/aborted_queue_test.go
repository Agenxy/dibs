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

func TestAbortedCodexWakeJoinsPostedContactAcrossRecoveryWindows(t *testing.T) {
	f, binary := newAbortedQueueEngine(t)
	e, ctx := f.e, f.ctx
	seedAbortedQueue(t, e, binary)
	alerts, detach, relayAttachErr := e.AttachHumanRelay()
	if relayAttachErr != nil {
		t.Fatal(relayAttachErr)
	}
	defer detach()
	posted := map[uint64]bool{}
	due := time.Now().Add(harnessenv.AppOpenRetryAfter + time.Minute)
	var lastContact uint64
	for range 3 {
		mail := sendAbortedQueueNotify(t, f)
		sweepAbortedQueueContacts(t, f, due)
		res, err := e.query(ctx, func() core.Result {
			m := e.state.Messages[mail]
			c := e.state.Contacts[m.ContactEscalatedAt]
			if c == nil {
				return nil
			}
			return core.Result{"serial": c.Serial, "reason": c.Reason, "count": c.Count}
		})
		if err != nil || res["reason"] != core.ContactQueueInterrupted {
			t.Fatalf("recovery window did not account for the new mail: %v / %v", res, err)
		}
		lastContact = res["serial"].(uint64)
		if !posted[lastContact] {
			select {
			case n := <-alerts:
				if n.Type != "contact" || n.Serial != lastContact {
					t.Fatalf("wrong person alert: %v", n)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("the contact did not reach the person route")
			}
			if err := e.ReportHumanDelivery(ctx, lastContact, "relay-fixture", "posted", ""); err != nil {
				t.Fatal(err)
			}
			posted[lastContact] = true
		}
		due = due.Add(core.ContactWindow + time.Minute)
	}
	count, err := e.query(ctx, func() core.Result {
		return core.Result{"mail": e.state.Contacts[lastContact].Count}
	})
	if err != nil || len(posted) != 1 || count["mail"] != 3 {
		t.Fatalf("unchanged interruption posted %d alerts and the last covered %v mail: %v", len(posted), count["mail"], err)
	}
}

func TestAbortedCodexWakeStartsNewContactAfterChangedEvidence(t *testing.T) {
	for _, mode := range []string{"later turn", "different diagnosis"} {
		t.Run(mode, func(t *testing.T) {
			f, binary := newAbortedQueueEngine(t)
			seedAbortedQueue(t, f.e, binary)
			firstMail := sendAbortedQueueNotify(t, f)
			reason := core.ContactQueueInterrupted
			if mode == "different diagnosis" {
				reason = core.ContactQueueStateUnknown
			}
			now := time.Now()
			first, err := f.e.query(f.ctx, func() core.Result {
				res, err := f.e.applyAndLedger(&core.Op{
					Kind: core.OpContactDiagnosed, AgentID: "worker", MsgSerial: firstMail, ContactReason: reason,
				}, now.Add(-5*time.Minute))
				if err != nil {
					return core.Result{"error": err}
				}
				return res
			})
			if err != nil || first["contact_serial"] == nil {
				t.Fatalf("setup did not record a previous contact: %v / %v", first, err)
			}
			if mode == "later turn" {
				appendAbortedQueueTurn(t, now.Add(-4*time.Minute))
			}
			newMail := sendAbortedQueueNotify(t, f)
			var stallMarker string
			if mode == "later turn" {
				// Admission already succeeded. Time out only the first contact
				// observation, as a loaded app-server can do.
				stallMarker = filepath.Join(t.TempDir(), "contact-probe")
				t.Setenv("DIBS_TEST_QUEUE_STALL_LIST_ONCE", stallMarker)
			}
			due := now.Add(harnessenv.AppOpenRetryAfter + time.Minute)
			sweepAbortedQueueContacts(t, f, due)
			firstSerial := first["contact_serial"].(uint64)
			waiting, err := f.e.query(f.ctx, func() core.Result {
				pending := f.e.queuedOpenContacts["worker"]
				return core.Result{
					"retry_at": pending.due, "unknown_since": pending.unknownSince,
					"new_alert":    f.e.state.Messages[newMail].ContactEscalatedAt,
					"old_resolved": !f.e.state.Contacts[firstSerial].ResolvedAt.IsZero(),
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			retryAt := waiting["retry_at"].(time.Time)
			if stallMarker != "" {
				if _, err := os.Stat(stallMarker); err != nil {
					t.Fatalf("setup: first contact probe did not reach the stalled queue read: %v", err)
				}
				if !waiting["unknown_since"].(time.Time).Equal(due) ||
					!retryAt.Equal(due.Add(contactActivityGrace)) ||
					waiting["new_alert"] != uint64(0) || waiting["old_resolved"] != false {
					t.Fatalf("an inconclusive probe did not preserve and reschedule the contact: %v", waiting)
				}
			}
			if !retryAt.IsZero() {
				// Drive the regular writer sweep at the scheduled retry, without
				// sending another wake or waiting two wall-clock minutes.
				if _, err := f.e.query(f.ctx, func() core.Result {
					f.e.sweep(retryAt)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				awaitQueuedContactProbe(t, f.e)
			}
			result, err := f.e.query(f.ctx, func() core.Result {
				next := f.e.state.Messages[newMail].ContactEscalatedAt
				out := core.Result{"new": next, "resolved": !f.e.state.Contacts[firstSerial].ResolvedAt.IsZero()}
				if c := f.e.state.Contacts[next]; c != nil {
					out["reason"] = c.Reason
				}
				return out
			})
			if err != nil || result["new"] == firstSerial || result["resolved"] != true ||
				result["reason"] != core.ContactQueueInterrupted {
				t.Fatalf("new evidence did not replace the old episode: %v / %v", result, err)
			}
		})
	}
}

func TestRestartedQueueContactWaitsForQueueObservationBeforeJoiningMail(t *testing.T) {
	binary := abortedQueueFixture(t)
	st := core.NewState("native-app", core.DefaultLimits())
	const workerToken, senderToken = "tok-worker", "tok-sender"
	base := time.Now().Add(-2 * time.Minute)
	var history []core.Event
	replay := func(op *core.Op) core.Result {
		t.Helper()
		res, events, err := st.Apply(op, base)
		if err != nil {
			t.Fatalf("replay %s: %v", op.Kind, err)
		}
		history = append(history, events...)
		return res
	}
	replay(&core.Op{
		Kind: core.OpRegister, Name: "worker", NewToken: workerToken, SessionID: testcodexipc.Thread,
		Agent: &core.AgentInfo{Harness: "Codex", Surface: harnessenv.ChatGPTApp},
	})
	replay(&core.Op{Kind: core.OpRegister, Name: "sender", NewToken: senderToken})
	first := replay(&core.Op{
		Kind: core.OpSendMessage, AgentID: "sender", To: "worker",
		MsgType: core.MsgNotify, RequestPriority: "high", Body: "already alerted",
	})["msg_serial"].(uint64)
	contact := replay(&core.Op{
		Kind: core.OpContactDiagnosed, AgentID: "worker", MsgSerial: first, ContactReason: core.ContactQueueInterrupted,
	})["contact_serial"].(uint64)
	replay(&core.Op{Kind: core.OpContactNotified, ContactSerial: contact})
	e := New(st, &memLedger{}, deadProber{}, history)
	e.SetHumanNotifier(noContactDesktop{})
	seedAbortedQueue(t, e, binary)
	ctx, cancel := context.WithCancel(context.Background())
	go e.Run(ctx)
	t.Cleanup(func() { cancel(); <-e.Done() })
	f := stalledWorkFixture{e: e, ctx: ctx, worker: workerToken, sender: senderToken}
	next := sendAbortedQueueNotify(t, f)
	joined := func() uint64 {
		t.Helper()
		r, err := e.query(ctx, func() core.Result {
			return core.Result{"contact": e.state.Messages[next].ContactEscalatedAt}
		})
		if err != nil {
			t.Fatal(err)
		}
		return r["contact"].(uint64)
	}
	if got := joined(); got != 0 {
		t.Fatalf("restart joined new mail to contact %d before observing the queue", got)
	}
	sweepAbortedQueueContacts(t, f, time.Now().Add(harnessenv.AppOpenRetryAfter+time.Minute))
	if got := joined(); got != contact {
		t.Fatalf("verified queue recovery joined contact %d, want %d", got, contact)
	}
}

func sendAbortedQueueNotify(t *testing.T, f stalledWorkFixture) uint64 {
	t.Helper()
	mail := contactReplayDo(t, f.e, f.ctx, &core.Op{
		Kind: core.OpSendMessage, Token: f.sender, To: "worker",
		MsgType: core.MsgNotify, RequestPriority: "high", Body: "new eligible mail",
	})["msg_serial"].(uint64)
	waitWakeDone(t, f.e, "worker")
	return mail
}

func sweepAbortedQueueContacts(t *testing.T, f stalledWorkFixture, due time.Time) {
	t.Helper()
	if _, err := f.e.query(f.ctx, func() core.Result {
		f.e.reconsiderQueuedOpenContacts(due)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	awaitQueuedContactProbe(t, f.e)
}

func appendAbortedQueueTurn(t *testing.T, started time.Time) {
	t.Helper()
	path := filepath.Join(os.Getenv("CODEX_HOME"), "sessions", "rollout-aborted-"+testcodexipc.Thread+".jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fmt.Fprintf(f, `{"type":"event_msg","timestamp":%q,"payload":{"type":"task_started","turn_id":"later-turn"}}`+"\n"+
		`{"type":"event_msg","timestamp":%q,"payload":{"type":"task_complete","turn_id":"later-turn"}}`+"\n",
		started.UTC().Format(time.RFC3339Nano), started.Add(time.Minute).UTC().Format(time.RFC3339Nano))
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("append fixture turn: %v / %v", err, closeErr)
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
	binary := abortedQueueFixture(t)
	e, ctx, worker, sender := nativeAppEngine(t)
	e.SetHumanNotifier(noContactDesktop{})
	e.SetWakeCommands(nil)
	return stalledWorkFixture{e: e, ctx: ctx, worker: worker, sender: sender}, binary
}

func abortedQueueFixture(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "codex")
	if out, err := exec.Command("go", "build", "-o", binary, "../wakeexec/testdata/codexqueue").CombinedOutput(); err != nil {
		t.Fatalf("build queue fixture: %v: %s", err, out)
	}
	testexec.PrepareExecutable(t, exec.Command(binary, "--version"))
	t.Setenv("DIBS_DIR", t.TempDir())
	testcodexipc.Start(t, "no-owner", nil)
	previous := shower
	shower = &harnessenv.Shower{
		Holds: func(string) bool { t.Error("interrupted queue recovery attempted app navigation"); return false },
		Open:  func([]string) error { t.Error("interrupted queue recovery opened the app thread"); return nil },
	}
	t.Cleanup(func() { shower = previous })
	return binary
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
