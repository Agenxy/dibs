// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

func TestStalledWorkWaitsForCodexTurnToEnd(t *testing.T) {
	f := newStalledWorkFixture(t, "idle", "blocked")
	coordinator := f.coordinator(t)
	request := f.stalledTestRequest(t, "approve")
	sessions := filepath.Join(os.Getenv("CODEX_HOME"), "sessions")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(sessions, "rollout-active-"+testcodexipc.Thread+".jsonl")
	rollout, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rollout.Close() })
	writeRow := func(kind string, at time.Time, payload map[string]any) {
		t.Helper()
		if err := json.NewEncoder(rollout).Encode(map[string]any{"type": kind, "timestamp": at, "payload": payload}); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	check := start.Add(workingWithin + time.Minute)
	writeRow("session_meta", start, map[string]any{"id": testcodexipc.Thread})
	writeRow("event_msg", start, map[string]any{"type": "task_started", "turn_id": "long-turn"})
	writeRow("response_item", check.Add(-time.Second), map[string]any{"type": "function_call_output"})
	if err := os.Chtimes(path, check.Add(-time.Second), check.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	f.stalledTestCheckIn(t, coordinator, check)
	r, err := f.e.query(f.ctx, func() core.Result {
		e := f.e
		worker := e.state.Agents["worker"]
		e.wakers.mu.Lock()
		e.wakers.noteAppBoardTurnLocked(worker.ID, nativeContactFence{
			created: worker.CreatedSerial, session: wakeSessionOf(worker), thread: threadIDOf(worker),
			queueEpoch: e.wakers.queueEpoch.Load(), commandEpoch: e.commandEpoch[worker.ID],
		}, harnessenv.TurnActivity{State: harnessenv.TurnInProgress, ObservedAt: check}, start)
		e.wakers.mu.Unlock()
		return core.Result{"held_or_sent": worker.StalledWorkNotice != nil}
	})
	if err != nil || r["held_or_sent"] != false {
		t.Fatalf("a mid-turn request became a stalled episode: %v / %v", r, err)
	}

	finished := check.Add(time.Second)
	writeRow("event_msg", finished, map[string]any{"type": "task_complete", "turn_id": "long-turn"})
	if err := os.Chtimes(path, finished, finished); err != nil {
		t.Fatal(err)
	}
	f.stalledTestCheckIn(t, coordinator, finished.Add(time.Second))
	mail := f.stalledTestReadNotice(t, coordinator)
	if !strings.Contains(mail.Body, fmt.Sprintf("Stalled request serials (1): %d\n", request)) {
		t.Fatalf("the finished turn did not report the open request: %q", mail.Body)
	}
}

func TestStalledWorkProgressStartsANewEpisode(t *testing.T) {
	f := newStalledWorkFixture(t, "idle", "blocked")
	coordinator := f.coordinator(t)
	request := f.stalledTestRequest(t, "approve")
	start := time.Now().Add(time.Second)
	firstCheck := start.Add(workingWithin + time.Minute)
	f.stalledTestCheckIn(t, coordinator, firstCheck)
	first := f.stalledTestReadNotice(t, coordinator)

	progressAt := firstCheck.Add(time.Minute)
	f.stalledTestOpAt(t, progressAt, &core.Op{
		Kind: core.OpRespond, Token: f.worker, MsgSerial: request, Disposition: "progress", Milestone: 1, Body: "finished the setup",
	})
	f.stalledTestCheckIn(t, coordinator, progressAt.Add(workingWithin-time.Minute))
	if recent := f.stalledTestReadNotice(t, coordinator); recent.Serial != first.Serial {
		t.Fatalf("recent progress produced a new notice at %d", recent.Serial)
	}
	f.stalledTestOpAt(t, progressAt.Add(workingWithin), &core.Op{
		Kind: core.OpRespond, Token: f.sender, MsgSerial: request, Disposition: "flag", Milestone: 1, Body: "recheck setup",
	})
	// The flag sends a wake. Let the mock app finish the response before
	// fixture cleanup cancels the engine's delivery context.
	waitWakeDone(t, f.e, "worker")
	f.stalledTestCheckIn(t, coordinator, progressAt.Add(workingWithin+time.Minute))
	second := f.stalledTestReadNotice(t, coordinator)
	if second.Serial <= first.Serial {
		t.Fatalf("recorded progress did not rearm the stale request: notice remained #%d", first.Serial)
	}
	if !strings.Contains(second.Body, "unchanged for 31m0s") {
		t.Fatalf("notice did not measure age from the progress report: %q", second.Body)
	}
}

func TestStalledWorkNoticeListsExactRequestSerialsBeyondPreview(t *testing.T) {
	f := newStalledWorkFixture(t, "idle", "blocked")
	coordinator := f.coordinator(t)
	serials := make([]string, 0, 5)
	for range 5 {
		serials = append(serials, fmt.Sprint(f.stalledTestRequest(t, "approve")))
	}
	queued := f.stalledTestRequest(t, "queue")
	parked := f.stalledTestRequest(t, "approve")
	contactReplayDo(t, f.e, f.ctx, &core.Op{
		Kind: core.OpSetSlot, Token: f.worker, SlotID: "s1", Text: stalledFixtureWork,
		Waiting: "CI", Refs: []string{fmt.Sprintf("request:%d", parked)},
	})
	waitWakeDone(t, f.e, "worker")
	f.stalledTestCheckIn(t, coordinator, time.Now().Add(workingWithin+time.Minute))
	mail := f.stalledTestReadNotice(t, coordinator)
	want := "Stalled request serials (5): " + strings.Join(serials, ", ")
	if !strings.Contains(mail.Body, want+"\n") || strings.Contains(mail.Body, "private request body") {
		t.Fatalf("want %q, omitting queued #%d and parked #%d: %q", want, queued, parked, mail.Body)
	}
}

func TestDiagnoseWakeListsCurrentStaleRequests(t *testing.T) {
	f := newStalledWorkFixture(t, "idle", "blocked")
	coordinator := f.coordinator(t)
	old := f.stalledTestRequest(t, "approve")
	f.stalledTestRequest(t, "approve") // fresh approval
	_, err := f.e.query(f.ctx, func() core.Result {
		f.e.state.Messages[old].TerminalAt = time.Now().Add(-workingWithin - time.Minute)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := f.e.DiagnoseWake(f.ctx, coordinator, "worker")
	stale, _ := result["stalled_work"].(core.Result)
	ids, _ := stale["request_serials"].([]uint64)
	if err != nil || !slices.Equal(ids, []uint64{old}) || stale["declaration_count"] != 0 {
		t.Fatalf("diagnose_wake stalled_work = %v, want only request %d: %v", stale, old, err)
	}
	if result, err := f.e.DiagnoseWake(f.ctx, f.worker, "worker"); !errors.Is(err, core.ErrNotCoordinator) &&
		result["error"] != core.ErrNotCoordinator {
		t.Fatalf("member diagnosis was not refused: %v / %v", result, err)
	}
}

func TestCheckInMarksTheSameStalledRequestsAsTheCoordinatorNotice(t *testing.T) {
	f := newStalledWorkFixture(t, "idle", "blocked")
	coordinator := f.coordinator(t)
	old := f.stalledTestRequest(t, "approve")
	queued := f.stalledTestRequest(t, "queue")
	parked := f.stalledTestRequest(t, "approve")
	contactReplayDo(t, f.e, f.ctx, &core.Op{
		Kind: core.OpSetSlot, Token: f.worker, SlotID: "s1", Text: stalledFixtureWork,
		Waiting: "CI", Refs: []string{fmt.Sprintf("request:%d", parked)},
	})
	checkAt := time.Now().Add(workingWithin + time.Minute)
	f.stalledTestCheckIn(t, coordinator, checkAt)
	notice := f.stalledTestReadNotice(t, coordinator)
	wantLine := fmt.Sprintf("\nStalled request serials (1): %d\n", old)
	if !strings.Contains(notice.Body, wantLine) {
		t.Fatalf("coordinator notice should report only #%d: %q", old, notice.Body)
	}

	result := f.stalledTestCheckIn(t, f.worker, checkAt)
	owed, _ := result["owed_work"].([]core.Result)
	if len(owed) != 3 {
		t.Fatalf("check_in should show the three owed requests: %v", owed)
	}
	var stalled []uint64
	for _, row := range owed {
		serial := row["msg_serial"].(uint64)
		if row["stalled"] != true {
			if row["unchanged_for_s"] != nil {
				t.Errorf("an unmarked request has a stall age: %v", row)
			}
			continue
		}
		stalled = append(stalled, serial)
		if age, ok := row["unchanged_for_s"].(int64); !ok || age < int64(workingWithin/time.Second) {
			t.Errorf("stalled request #%d has invalid age %v", serial, row["unchanged_for_s"])
		}
	}
	if !slices.Equal(stalled, []uint64{old}) {
		t.Fatalf("check_in marks %v, notice lists #%d. Queued #%d and parked #%d are still owed", stalled, old, queued, parked)
	}

	progressAt := checkAt.Add(time.Minute)
	f.stalledTestOpAt(t, progressAt, &core.Op{
		Kind: core.OpRespond, Token: f.worker, MsgSerial: old, Disposition: "progress", Milestone: 1, Body: "finished the setup",
	})
	result = f.stalledTestCheckIn(t, f.worker, progressAt.Add(workingWithin-time.Second))
	owed, _ = result["owed_work"].([]core.Result)
	findOld := func(row core.Result) bool { return row["msg_serial"] == old }
	if i := slices.IndexFunc(owed, findOld); i < 0 || owed[i]["stalled"] != nil || owed[i]["unchanged_for_s"] != nil {
		t.Fatalf("recent progress should clear #%d's stall marker and age, while leaving it owed: %v", old, owed)
	}
	result = f.stalledTestCheckIn(t, f.worker, progressAt.Add(workingWithin))
	owed, _ = result["owed_work"].([]core.Result)
	if i := slices.IndexFunc(owed, findOld); i < 0 || owed[i]["stalled"] != true || owed[i]["unchanged_for_s"] != int64(workingWithin/time.Second) {
		t.Fatalf("#%d should be stalled exactly one threshold after progress: %v", old, owed)
	}
}

func TestOwedWorkParkHintParksAStalledRequest(t *testing.T) {
	f := newStalledWorkFixture(t, "idle", "blocked")
	coordinator := f.coordinator(t)
	approved := f.stalledTestRequest(t, "approve")
	queued := f.stalledTestRequest(t, "queue")
	checkAt := time.Now().Add(workingWithin + time.Minute)
	f.stalledTestCheckIn(t, coordinator, checkAt)
	notice := f.stalledTestReadNotice(t, coordinator)
	owed := func(serial uint64, at time.Time) core.Result {
		t.Helper()
		result := f.stalledTestCheckIn(t, f.worker, at)
		rows, _ := result["owed_work"].([]core.Result)
		for _, row := range rows {
			if row["msg_serial"] == serial {
				return row
			}
		}
		t.Fatalf("request #%d missing from owed_work: %v", serial, rows)
		return nil
	}
	row := owed(approved, checkAt)
	if row["stalled"] != true {
		t.Fatalf("approved request must start stalled: %v", row)
	}
	if row := owed(queued, checkAt); row["park"] != nil {
		t.Fatalf("queued request must not advertise parking: %v", row)
	}
	hint, _ := row["park"].(string)
	if hint == "" {
		t.Fatalf("approved stalled request missing its park call: %v", row)
	}
	if !strings.Contains(notice.Body, "`"+hint+"`") {
		t.Fatalf("coordinator notice must give the worker the same park call %q: %q", hint, notice.Body)
	}
	var label, waiting, ref string
	if _, err := fmt.Sscanf(hint, "declare(text:%q, waiting:%q, refs:[%q])", &label, &waiting, &ref); err != nil {
		t.Fatalf("invalid declare call %q: %v", hint, err)
	}
	if waiting != "<what it waits on>" {
		t.Fatalf("park hint must show where the worker supplies a reason: %q", hint)
	}
	parkAt := checkAt.Add(time.Second)
	f.stalledTestOpAt(t, parkAt, &core.Op{
		Kind: core.OpSetSlot, Token: f.worker, Text: label, Waiting: "CI", Refs: []string{ref},
	})
	row = owed(approved, parkAt)
	if row["state"] != core.MsgStateApproved || row["stalled"] != nil || row["unchanged_for_s"] != nil || row["park"] != hint {
		t.Fatalf("following %q should park the request and leave it approved and owed: %v", hint, row)
	}
}

func (f stalledWorkFixture) stalledTestRequest(t *testing.T, disposition string) uint64 {
	t.Helper()
	result := contactReplayDo(t, f.e, f.ctx, &core.Op{
		Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgRequest, Body: "private request body",
		Milestones: []string{"setup"},
	})
	serial, ok := result["msg_serial"].(uint64)
	if !ok || serial == 0 {
		t.Fatalf("setup send: %v", result)
	}
	result = contactReplayDo(t, f.e, f.ctx, &core.Op{
		Kind: core.OpRespond, Token: f.worker, MsgSerial: serial, Disposition: disposition,
	})
	if result["state"] != disposition+"d" {
		t.Fatalf("setup %s #%d: %v", disposition, serial, result)
	}
	waitWakeDone(t, f.e, "worker")
	return serial
}

func (f stalledWorkFixture) stalledTestCheckIn(t *testing.T, token string, now time.Time) core.Result {
	t.Helper()
	return f.stalledTestOpAt(t, now, &core.Op{Kind: core.OpAckBoard, Token: token, MailboxPage: true})
}

// Advance the clock at the writer. Approval and progress use normal ingress,
// and the coordinator's check-in performs the real stalled-work observation.
func (f stalledWorkFixture) stalledTestOpAt(t *testing.T, now time.Time, op *core.Op) core.Result {
	t.Helper()
	result, err := f.e.query(f.ctx, func() core.Result {
		result, err := f.e.exec(op, now)
		if err != nil {
			return core.Result{"error": err}
		}
		return result
	})
	if err != nil || result["error"] != nil || result["ok"] != true {
		t.Fatalf("%s at %s: %v / %v", op.Kind, now, result, err)
	}
	return result
}

func (f stalledWorkFixture) stalledTestReadNotice(t *testing.T, token string) *core.Message {
	t.Helper()
	result, err := f.e.query(f.ctx, func() core.Result {
		notice := f.e.state.Agents["worker"].StalledWorkNotice
		if notice == nil {
			return nil
		}
		m := f.e.state.Messages[notice.NoticeSerial]
		if m == nil || m.To != f.e.state.AgentByToken(token).ID {
			return nil
		}
		return core.Result{"message": *m}
	})
	mail, ok := result["message"].(core.Message)
	if err != nil || !ok {
		t.Fatalf("read stalled work notice: %v / %v", result, err)
	}
	return &mail
}
