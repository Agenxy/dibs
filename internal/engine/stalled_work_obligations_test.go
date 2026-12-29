// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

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

func TestCheckInShowsStalledRequestsOnDemand(t *testing.T) {
	f := newStalledWorkFixture(t, "idle", "blocked")
	old := f.stalledTestRequest(t, "approve")
	queued := f.stalledTestRequest(t, "queue")
	parked := f.stalledTestRequest(t, "approve")
	contactReplayDo(t, f.e, f.ctx, &core.Op{
		Kind: core.OpSetSlot, Token: f.worker, SlotID: "s1", Text: stalledFixtureWork,
		Waiting: "CI", Refs: []string{fmt.Sprintf("request:%d", parked)},
	})
	checkAt := time.Now().Add(workingWithin + time.Minute)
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
		t.Fatalf("check_in marks %v, want #%d. Queued #%d and parked #%d are still owed", stalled, old, queued, parked)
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
	approved := f.stalledTestRequest(t, "approve")
	queued := f.stalledTestRequest(t, "queue")
	checkAt := time.Now().Add(workingWithin + time.Minute)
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
