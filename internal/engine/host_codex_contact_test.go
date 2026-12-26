// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/wakeexec"
)

func TestJoinedCodexAcceptedContactChecksDestinationTurn(t *testing.T) {
	for _, scenario := range []string{"busy", "ahead", "behind", "quiet", "mail-read", "old-bridge"} {
		t.Run(scenario, func(t *testing.T) {
			verifyJoinedCodexAcceptedContact(t, scenario)
		})
	}
}

const (
	joinedContactHost   = "joined-contact-test"
	joinedContactThread = "a79f38c1-cb8c-4325-83fc-6c18720afac6"
)

type joinedCodexContactFixture struct {
	e              *Engine
	ctx, joined    context.Context
	worker, sender string
	do             func(context.Context, core.Op) core.Result
	receive        func(string) WakeRequest
	detach         func()
}

func newJoinedCodexContactFixture(t *testing.T, modern bool) joinedCodexContactFixture {
	t.Helper()
	host, thread := joinedContactHost, joinedContactThread
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	e := New(core.NewState("hub", core.DefaultLimits()), &memLedger{}, deadProber{})
	e.SetHostID("hub")
	e.SetHumanNotifier(noContactDesktop{})
	go e.Run(ctx)
	t.Cleanup(func() { cancel(); <-e.Done() })
	stopWakeTimersOnCleanup(t, e)
	cred, err := e.HostCredentialByHuman(ctx, "add", host, "Joined contact fixture")
	if err != nil {
		t.Fatal(err)
	}
	joined, closeAuth, err := e.AuthenticateHost(ctx, cred["credential"].(string))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeAuth)
	do := func(ctx context.Context, op core.Op) core.Result {
		t.Helper()
		r, err := e.Do(ctx, &op)
		if err != nil || r["error"] != nil {
			t.Fatalf("fixture operation %s: %v / %v", op.Kind, r, err)
		}
		return r
	}
	worker := do(joined, core.Op{
		Kind: core.OpRegister, Name: "worker", SessionID: thread,
		Agent: &core.AgentInfo{HostID: host, Harness: "Codex", Surface: harnessenv.ChatGPTApp},
	})["token"].(string)
	sender := do(ctx, core.Op{Kind: core.OpRegister, Name: "sender"})["token"].(string)
	requests, detach, err := e.AttachHostBridgeCapabilities(host, []string{"codex"}, nil, 0,
		true, true, true, false, false, true, false, false, modern, modern)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(detach)
	receive := func(stage string) WakeRequest {
		t.Helper()
		select {
		case r := <-requests:
			return r
		case <-ctx.Done():
			t.Fatalf("%s: no request reached the enrolled host", stage)
			return WakeRequest{}
		}
	}
	return joinedCodexContactFixture{e, ctx, joined, worker, sender, do, receive, detach}
}

func verifyJoinedCodexAcceptedContact(t *testing.T, scenario string) {
	t.Helper()
	f := newJoinedCodexContactFixture(t, scenario != "old-bridge")
	e, ctx, joined := f.e, f.ctx, f.joined
	worker, sender, do, receive := f.worker, f.sender, f.do, f.receive
	host, thread := joinedContactHost, joinedContactThread

	id := do(ctx, core.Op{
		Kind: core.OpSendMessage, Token: sender, To: "worker",
		MsgType: core.MsgRequest, Body: "joined contact marker",
	})["msg_serial"].(uint64)
	wr := receive("native wake")
	if wr.Thread != thread || wr.ReadOnly() ||
		!e.ReportJoinedHostWakeResult(joined, WakeResult{ID: wr.ID, Host: host, OK: true, NativeDelivery: "steered"}) {
		t.Fatalf("setup: failed native acceptance: %+v", wr)
	}
	for {
		r, err := e.query(ctx, func() core.Result {
			return core.Result{"accepted": !e.acceptedContacts["worker"].items[id].IsZero()}
		})
		if err != nil {
			t.Fatal("setup: did not record the native acceptance")
		}
		if r["accepted"] == true {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("setup: did not record the native acceptance")
		case <-time.After(10 * time.Millisecond):
		}
	}
	now := time.Now()
	r, err := e.query(ctx, func() core.Result {
		contact, ok := e.acceptedContacts["worker"]
		if !ok || contact.items[id].IsZero() {
			return core.Result{"setup": false}
		}
		contact.items[id] = now.Add(-acceptedContactAfter)
		e.sweep(now)
		return core.Result{"setup": true, "alerts": len(e.state.Contacts)}
	})
	if err != nil || r["setup"] != true {
		t.Fatalf("setup: native acceptance did not track original mail: %v / %v", r, err)
	}
	if scenario == "old-bridge" {
		if r["alerts"] != 1 {
			t.Fatalf("an old bridge should keep the unconfirmed contact: %v", r)
		}
		return
	}
	if r["alerts"] != 0 {
		t.Fatalf("scheduled contact escalated before asking the destination host: %v", r)
	}
	probe := receive("read-only contact check")
	for !probe.ReadOnly() {
		if !e.ReportJoinedHostWakeResult(joined, WakeResult{ID: probe.ID, Host: host, OK: true, NativeDelivery: "settled"}) {
			t.Fatalf("setup: could not settle concurrent wake: %+v", probe)
		}
		probe = receive("read-only contact check")
	}
	if !probe.ReadOnly() || probe.Thread != thread || probe.CodexCheck == nil || probe.CodexCheck.Nonce == "" {
		t.Fatalf("wrong observation route: %+v", probe)
	}
	if scenario == "mail-read" {
		if _, err := e.ReadMail(WithHostAgentToken(joined, worker), worker, id, false); err != nil {
			t.Fatal(err)
		}
	}
	active := time.Time{}
	var skew time.Duration
	switch scenario {
	case "ahead":
		skew = 5 * time.Minute
	case "behind":
		skew = -5 * time.Minute
	}
	busy := scenario == "busy" || skew != 0
	if busy {
		active = now.Add(skew - 6*time.Hour)
	}
	raw, err := json.Marshal(map[string]any{"id": probe.ID, "host": host, "codex_observation": map[string]any{
		"nonce":   probe.CodexCheck.Nonce,
		"contact": map[string]any{"started_at": active, "observed_at": time.Now().Add(skew)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	var report WakeResult
	if err := json.Unmarshal(raw, &report); err != nil || !e.ReportJoinedHostWakeResult(joined, report) {
		t.Fatalf("host contact observation refused: %v", err)
	}
	for {
		r, err := e.query(ctx, func() core.Result {
			busy := false
			for _, n := range e.notices["sender"] {
				busy = busy || strings.Contains(n.Text, "queued behind a running turn")
			}
			e.wakeWorkers.mu.Lock()
			checking := false
			for _, job := range e.wakeWorkers.active {
				checking = checking || job.Attempt == "joined-codex-contact"
			}
			e.wakeWorkers.mu.Unlock()
			return core.Result{"alerts": len(e.state.Contacts), "busy": busy, "checking": checking}
		})
		if err != nil {
			t.Fatalf("contact observation did not settle: %v", err)
		}
		if scenario == "quiet" && r["alerts"] == 1 || busy && r["alerts"] == 0 && r["busy"] == true {
			break
		}
		if busy && r["alerts"] != 0 {
			t.Fatalf("the joined clock offset %v caused a false contact alert: %v", skew, r)
		}
		if scenario == "mail-read" && r["checking"] == false {
			if r["alerts"] != 0 {
				t.Fatalf("read mail produced a delayed contact alert: %v", r)
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("wrong outcome for %s: %v", scenario, r)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// The joined clock dates the exact item and the host's sample. Exercise the
// authenticated result endpoint with both stamps shifted together, as if the
// two boards' clocks disagree. The hub's request and receive times remain real.
func TestJoinedFailedQueueOpenWithClockOffset(t *testing.T) {
	for _, tc := range []struct {
		name string
		skew time.Duration
	}{{"ahead", 5 * time.Minute}, {"behind", -5 * time.Minute}} {
		t.Run(tc.name, func(t *testing.T) {
			verifyJoinedFailedQueueOpenWithClockOffset(t, tc.skew)
		})
	}
}

func verifyJoinedFailedQueueOpenWithClockOffset(t *testing.T, skew time.Duration) {
	t.Helper()
	f := newJoinedCodexContactFixture(t, true)
	f.do(f.ctx, core.Op{
		Kind: core.OpSendMessage, Token: f.sender, To: "worker",
		MsgType: core.MsgRequest, Body: "queued contact marker",
	})
	wr := f.receive("cold input")
	if wr.ReadOnly() || wr.Thread != joinedContactThread {
		t.Fatalf("setup: wrong wake: %+v", wr)
	}
	send := func(fields map[string]any, id uint64) bool {
		t.Helper()
		fields["host"], fields["id"] = joinedContactHost, id
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		var report WakeResult
		if err := json.Unmarshal(raw, &report); err != nil {
			t.Fatal(err)
		}
		return f.e.ReportJoinedHostWakeResult(f.joined, report)
	}

	issued := time.Now().Add(skew).UTC()
	// Send both spellings so the regression can be run on the baseline with
	// its single result as well as on the negotiated two-result protocol.
	if !send(map[string]any{
		"ok": true, "native_delivery": wakeexec.QueueOnly,
		"queued_input_at": issued, "failed_queue_open": issued,
	}, wr.ID) {
		t.Fatal("setup: queue admission was refused")
	}
	wire, err := json.Marshal(wr)
	if err != nil {
		t.Fatal(err)
	}
	usesSeparateResult := strings.Contains(string(wire), `"track_queue_open":true`)
	if usesSeparateResult {
		owed, err := f.e.HostWakeOwed(f.joined, wr.ID, joinedContactHost)
		if err != nil || !owed {
			t.Fatalf("queue acknowledgment removed the original open fence: %v / %v", owed, err)
		}
		if !send(map[string]any{"queue_open_result": "failed"}, wr.ID) {
			t.Fatal("the admitted queue receipt did not accept its open failure")
		}
		if send(map[string]any{"queue_open_result": "failed"}, wr.ID) {
			t.Fatal("an open failure replay was accepted")
		}
	}
	probe := f.receive("joined failed-open queue observation")
	for !probe.ReadOnly() {
		if !send(map[string]any{"ok": true, "native_delivery": "settled"}, probe.ID) {
			t.Fatalf("setup: could not settle concurrent wake %+v", probe)
		}
		probe = f.receive("joined failed-open queue observation")
	}
	if probe.CodexCheck == nil || !probe.CodexCheck.QueueIssuedAt.Equal(issued) {
		t.Fatalf("the hub changed the destination's exact queue receipt time: %+v", probe)
	}
	if !send(map[string]any{"codex_observation": map[string]any{
		"nonce":   probe.CodexCheck.Nonce,
		"contact": map[string]any{"observed_at": time.Now().Add(skew), "queue": wakeexec.QueueContactReady},
	}}, probe.ID) {
		t.Fatal("the joined bridge's quiet queue result was refused")
	}
	for {
		r, err := f.e.query(f.ctx, func() core.Result {
			return core.Result{"alerts": len(f.e.state.Contacts)}
		})
		if err != nil {
			t.Fatalf("no failed-open contact after %v clock offset: %v", skew, err)
		}
		if r["alerts"] == 1 {
			break
		}
		select {
		case <-f.ctx.Done():
			t.Fatalf("no failed-open contact after %v clock offset: %v", skew, r)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestJoinedNativeTurnReceiptUsesHubClockForContactAndAge(t *testing.T) {
	for _, tc := range []struct {
		name  string
		skew  time.Duration
		read  bool
		watch bool
	}{
		{"board-contact-after-offer", 45 * time.Minute, true, false},
		{"new-receipt-with-old-host-clock", -45 * time.Minute, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newJoinedCodexContactFixture(t, true)
			id := f.do(f.ctx, core.Op{
				Kind: core.OpSendMessage, Token: f.sender, To: "worker",
				MsgType: core.MsgQuestion, Body: "joined native receipt",
			})["msg_serial"].(uint64)
			wr := f.receive("native input")
			if wr.ReadOnly() {
				t.Fatalf("wrong original offer: %+v", wr)
			}
			if tc.read {
				if _, err := f.e.ReadMail(WithHostAgentToken(f.joined, f.worker), f.worker, id, false); err != nil {
					t.Fatal(err)
				}
			}
			offered := time.Now().Add(tc.skew)
			if !f.e.ReportJoinedHostWakeResult(f.joined, WakeResult{
				ID: wr.ID, Host: joinedContactHost,
				OK: true, NativeDelivery: "accepted", CodexTurn: &harnessenv.CodexTurnReceipt{
					ID: "joined-turn", OfferedAt: offered,
				},
			}) {
				t.Fatal("setup: the hub refused the accepted input")
			}
			for {
				r, err := f.e.query(f.ctx, func() core.Result {
					if !f.e.commandWritten["mail:"+noticeKey("worker", id)] {
						return nil
					}
					f.e.sweep(time.Now())
					got := f.e.nativeTurnWatches["worker"].turns[1]
					return core.Result{"watched": got.ID != "", "offered": got.OfferedAt}
				})
				if err != nil {
					t.Fatal("accepted input did not settle:", err)
				}
				if r != nil {
					if r["watched"] != tc.watch || tc.watch && !r["offered"].(time.Time).Equal(offered) {
						t.Fatalf("wrong hub contact/age decision or rewritten app timestamp: %v", r)
					}
					break
				}
				select {
				case <-f.ctx.Done():
					t.Fatal("accepted input did not settle")
				case <-time.After(10 * time.Millisecond):
				}
			}
		})
	}
}

func TestJoinedQueueAdmissionSchedulesContactWithoutOpenFailure(t *testing.T) {
	for _, scenario := range []string{"lost-ack-reply", "bridge-replaced", "open-finished", "no-bridge", "old-bridge"} {
		t.Run(scenario, func(t *testing.T) {
			verifyJoinedQueueAdmissionFollowup(t, scenario)
		})
	}
}

func verifyJoinedQueueAdmissionFollowup(t *testing.T, scenario string) {
	t.Helper()
	f := newJoinedCodexContactFixture(t, true)
	f.do(f.ctx, core.Op{
		Kind: core.OpSendMessage, Token: f.sender, To: "worker",
		MsgType: core.MsgRequest, Body: "retained queue input",
	})
	wr := f.receive("cold wake")
	issued := time.Now().UTC()
	if !wr.TrackQueueOpen || !f.e.ReportJoinedHostWakeResult(f.joined, WakeResult{
		ID: wr.ID, Host: joinedContactHost, OK: true, NativeDelivery: wakeexec.QueueOnly, QueuedInputAt: issued,
	}) {
		t.Fatalf("setup: missing queue admission: %+v", wr)
	}
	var replacement <-chan WakeRequest
	switch scenario {
	case "open-finished":
		if !f.e.ReportJoinedHostWakeResult(f.joined, WakeResult{ID: wr.ID, Host: joinedContactHost, QueueOpenResult: "finished"}) {
			t.Fatal("setup: finished app-open report was refused")
		}
	case "bridge-replaced", "old-bridge":
		modern := scenario == "bridge-replaced"
		stream, closeBridge, err := f.e.AttachHostBridgeCapabilities(joinedContactHost, []string{"codex"}, nil, 0,
			true, true, true, false, false, true, false, false, modern, modern)
		if err != nil {
			t.Fatal(err)
		}
		defer closeBridge()
		replacement = stream
		if f.e.ReportJoinedHostWakeResult(f.joined, WakeResult{ID: wr.ID, Host: joinedContactHost, QueueOpenResult: "failed"}) {
			t.Fatal("the new bridge inherited the old bridge's open-result lease")
		}
	case "no-bridge":
		f.detach()
	}

	now := time.Now()
	res, err := f.e.query(f.ctx, func() core.Result {
		pending, ok := f.e.queuedOpenContacts["worker"]
		if !ok || !pending.plan.queueOutcome.IssuedAt.Equal(issued) {
			return core.Result{"scheduled": false}
		}
		alerts := len(f.e.state.Contacts)
		pending.due = now
		f.e.queuedOpenContacts["worker"] = pending
		f.e.sweep(now)
		return core.Result{"scheduled": true, "initial_alerts": alerts}
	})
	if err != nil || res["scheduled"] != true || res["initial_alerts"] != 0 {
		t.Fatalf("%s did not preserve the delayed check for the admitted input: %v / %v", scenario, res, err)
	}

	if scenario != "no-bridge" && scenario != "old-bridge" {
		receive := f.receive
		if replacement != nil {
			receive = func(stage string) WakeRequest {
				select {
				case r := <-replacement:
					return r
				case <-f.ctx.Done():
					t.Fatalf("%s: no request reached replacement bridge", stage)
					return WakeRequest{}
				}
			}
		}
		probe := receive("retained-input follow-up")
		for !probe.ReadOnly() {
			if !f.e.ReportJoinedHostWakeResult(f.joined, WakeResult{
				ID: probe.ID, Host: joinedContactHost, OK: true, NativeDelivery: "settled",
			}) {
				t.Fatalf("setup: could not settle concurrent input: %+v", probe)
			}
			probe = receive("retained-input follow-up")
		}
		if probe.CodexCheck == nil || !probe.CodexCheck.QueueIssuedAt.Equal(issued) {
			t.Fatalf("wrong original input in follow-up: %+v", probe)
		}
		if !f.e.ReportJoinedHostWakeResult(f.joined, WakeResult{
			ID: probe.ID, Host: joinedContactHost, CodexObservation: &CodexHostObservation{
				Nonce:   probe.CodexCheck.Nonce,
				Contact: &CodexContactObservation{ObservedAt: time.Now(), Queue: wakeexec.QueueContactReady},
			},
		}) {
			t.Fatal("the current bridge's retained-input observation was refused")
		}
	}
	for {
		res, err := f.e.query(f.ctx, func() core.Result { return core.Result{"alerts": len(f.e.state.Contacts)} })
		if err != nil {
			t.Fatal("follow-up did not record unconfirmed delivery:", err)
		}
		if res["alerts"] == 1 {
			return
		}
		select {
		case <-f.ctx.Done():
			t.Fatalf("follow-up did not record one unconfirmed delivery: %v", res)
		case <-time.After(10 * time.Millisecond):
		}
	}
}
