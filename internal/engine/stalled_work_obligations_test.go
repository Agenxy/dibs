// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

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

func (f stalledWorkFixture) stalledTestCheckIn(t *testing.T, token string, now time.Time) {
	t.Helper()
	f.stalledTestOpAt(t, now, &core.Op{Kind: core.OpAckBoard, Token: token, MailboxPage: true})
}

// Advance the clock at the writer. Approval and progress use normal ingress,
// and the coordinator's check-in performs the real stalled-work observation.
func (f stalledWorkFixture) stalledTestOpAt(t *testing.T, now time.Time, op *core.Op) {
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
