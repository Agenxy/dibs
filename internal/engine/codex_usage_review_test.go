// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func usageReviewSend(t *testing.T, f usageCheckFixture, token string) uint64 {
	t.Helper()
	r := f.senderWakeOp(t, &core.Op{Kind: core.OpSendMessage, Token: token, To: "worker", MsgType: core.MsgNotify, Body: "usage review fixture"})
	return r["msg_serial"].(uint64)
}

func usageReviewNotices(t *testing.T, f usageCheckFixture, sender string) map[uint64]time.Time {
	t.Helper()
	var result map[uint64]time.Time
	_, err := f.e.query(f.ctx, func() core.Result {
		result = map[uint64]time.Time{}
		for _, n := range f.e.notices[sender] {
			if n.Kind == senderUsageWake {
				result[n.Msg] = n.At
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestUsageHeldMailReconsidersOnOwnObservedSuccess(t *testing.T) {
	f := newUsageCheckFixture(t)
	id := usageReviewSend(t, f, f.sender)
	waitUsageReceipt(t, f, id, "held")
	f.write(map[string]any{"type": "task_started", "turn_id": "recovery"})
	f.write(map[string]any{"type": "task_complete", "turn_id": "recovery", "last_agent_message": "success"})
	// No second mail or direct call to the recovery helper: the watcher must
	// reconsider the already-pending held message on the terminal event.
	awaitNative(t, f.ipc, 2)
}

func TestUsageAcceptedAttemptAndReleaseDoNotWakeSender(t *testing.T) {
	for _, mode := range []string{"accepted-attempt", "release"} {
		t.Run(mode, func(t *testing.T) {
			f := newUsageCheckFixture(t)
			id := usageReviewSend(t, f, f.sender)
			waitUsageReceipt(t, f, id, "held")
			before := usageReviewNotices(t, f, "sender")[id]
			if before.IsZero() {
				t.Fatal("setup: initial held episode produced no sender notice")
			}
			if mode == "release" {
				f.write(map[string]any{"type": "task_started", "turn_id": "recovered"})
				f.write(map[string]any{"type": "task_complete", "turn_id": "recovered", "last_agent_message": "success"})
			} else {
				_, err := f.e.query(f.ctx, func() core.Result {
					f.e.currentUsageWake(f.e.state.Agents["worker"]).after = time.Now().Add(-time.Second)
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				usageReviewSend(t, f, f.sender)
			}
			deadline := time.Now().Add(3 * time.Second)
			for {
				r, err := f.e.query(f.ctx, func() core.Result {
					u := f.e.currentUsageWake(f.e.state.Agents["worker"])
					if u != nil && u.view != nil && u.view["usage_wake"] == "attempt_pending" {
						return core.Result{"pending": true}
					}
					return core.Result{"pending": u != nil && u.checking, "recovered": f.e.codexTurnCauses["worker"].cause == ""}
				})
				if err != nil {
					t.Fatal(err)
				}
				if r["pending"] != true && (mode != "release" || r["recovered"] == true) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("terminal/attempt event never settled")
				}
				<-time.After(10 * time.Millisecond)
			}
			if after := usageReviewNotices(t, f, "sender")[id]; !after.IsZero() && !after.Equal(before) {
				t.Fatalf("%s replaced a held wake with non-held news: %s -> %s", mode, before, after)
			}
		})
	}
}

func TestUsageSameEpisodeBackoffDoesNotRepeatHeldWake(t *testing.T) {
	f := newUsageCheckFixture(t)
	id := usageReviewSend(t, f, f.sender)
	waitUsageReceipt(t, f, id, "held")
	before := usageReviewNotices(t, f, "sender")[id]
	_, err := f.e.query(f.ctx, func() core.Result {
		f.e.currentUsageWake(f.e.state.Agents["worker"]).after = time.Now().Add(-time.Second)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	secondSend := f.senderWakeOp(t, &core.Op{Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgRequest, Body: "canonical unread recovery"})
	second := secondSend["msg_serial"].(uint64)
	waitUsageReceipt(t, f, second, "attempted")
	third := usageReviewSend(t, f, f.sender)
	waitUsageReceipt(t, f, third, "held")
	if after := usageReviewNotices(t, f, "sender")[id]; !after.IsZero() && !after.Equal(before) {
		t.Fatalf("a later backoff boundary re-woke the same message/episode: %s -> %s", before, after)
	}
}

func TestUsageNoticesExcludeHumanRetiredAndSelfSenders(t *testing.T) {
	for _, kind := range []string{"human", "retired", "self"} {
		t.Run(kind, func(t *testing.T) {
			f := newUsageCheckFixture(t)
			f.e.SetWakePolicy(WakeNone)
			var token, sender string
			switch kind {
			case "human":
				var err error
				sender, token, err = f.e.HumanAgent(f.ctx)
				if err != nil {
					t.Fatal(err)
				}
			case "retired":
				sender = "retiring"
				token = f.senderWakeOp(t, &core.Op{Kind: core.OpRegister, Name: sender})["token"].(string)
			case "self":
				sender, token = "worker", f.worker
			}
			id := usageReviewSend(t, f, token)
			if kind == "retired" {
				f.senderWakeOp(t, &core.Op{Kind: core.OpSignOff, Token: token})
			}
			f.e.SetWakePolicy(WakeAll)
			live := usageReviewSend(t, f, f.sender)
			waitUsageReceipt(t, f, live, "held")
			v, err := f.e.query(f.ctx, func() core.Result {
				u := f.e.currentUsageWake(f.e.state.Agents["worker"])
				return core.Result{"captured": u.items[id] != nil}
			})
			if err != nil || v["captured"] == true || len(usageReviewNotices(t, f, sender)) != 0 {
				t.Fatalf("excluded %s sender acquired a usage notice/wake: %v %v", kind, v, err)
			}
		})
	}
}

func TestUsageRunningTurnTakesOrdinaryLiveTurnPath(t *testing.T) {
	f := newUsageCheckFixture(t)
	stopSenderWakeWatcher(t, f.acceptedContactFixture)
	f.write(map[string]any{"type": "task_started", "turn_id": "working-after-limit"})
	sent := f.senderWakeOp(t, &core.Op{Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgRequest, Body: "ordinary live-turn request"})
	id := sent["msg_serial"].(uint64)
	awaitNative(t, f.ipc, 2)
	waitWakeDone(t, f.e, "worker")
	read, err := f.e.ReadMail(f.ctx, f.sender, id, false)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := read["queue_wake"].(core.Result); v["usage_wake"] != nil {
		t.Fatalf("working turn misreported as usage-limited: %v", read)
	}
	v, err := f.e.query(f.ctx, func() core.Result { return f.e.queueWakeView(f.e.state.Agents["worker"], time.Now()) })
	if err != nil || v["native_delivery"] != "accepted" || v["usage_wake"] != nil {
		t.Fatalf("active turn lost the ordinary app receipt: %v %v", v, err)
	}
}
