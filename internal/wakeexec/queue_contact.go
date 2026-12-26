// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package wakeexec

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"time"

	"github.com/agenxy/dibs/internal/harnessenv"
)

// The external process edge is replaceable; queue matching and rollout reads
// still run through the production RPC observation in tests.
var queueAppLifetime = func() *atomic.Value {
	v := new(atomic.Value)
	v.Store(harnessenv.ObserveWakeAppLifetime)
	return v
}()

// QueueContactEvidence is the read-only verdict for one dated Dibs queue
// item. Unknown evidence is separate from confirmed activity.
type QueueContactEvidence uint8

// QueueContactWait is inconclusive. Gone ends the candidate, Ready confirms
// a quiet thread with the original item still pending, and Active defers it.
const (
	QueueContactWait QueueContactEvidence = iota
	QueueContactGone
	QueueContactReady
	QueueContactActive
)

// ObserveQueueContact checks the exact retained notice and the thread's
// persisted activity in one bounded, read-only app-server connection.
func ObserveQueueContact(
	ctx context.Context, binary, thread string, issuedAt, idleBefore time.Time,
) QueueContactEvidence {
	evidence, _ := ObserveQueueContactTurn(ctx, binary, thread, issuedAt, idleBefore)
	return evidence
}

// ObserveQueueContactTurn also dates an active turn whose start rolled out
// of the bounded transcript tail. Metadata never replaces a completed rollout
// or manufactures fresh activity.
func ObserveQueueContactTurn(
	ctx context.Context, binary, thread string, issuedAt, idleBefore time.Time,
) (QueueContactEvidence, harnessenv.WakeTurn) {
	ctx, cancel := context.WithTimeout(ctx, queueProbeTimeout)
	defer cancel()
	evidence := QueueContactWait
	var turn harnessenv.WakeTurn
	withQueueRPC(ctx, binary, func(rpc queueRPC) {
		p := rpc.matchingReceipt(thread, issuedAt.Truncate(time.Second), false)
		if p.receipt == "missing_or_dispatched" || p.receipt == "wrong_timestamp" {
			evidence = QueueContactGone
			return
		}
		threadEvidence := rpc.threadContactEvidence(ctx, thread, idleBefore)
		if threadEvidence == QueueContactActive || p.receipt == "matched" {
			evidence = threadEvidence
		}
		if threadEvidence == QueueContactActive {
			turn = rpc.activeContactTurn(ctx, thread, idleBefore)
		}
	})
	return evidence, turn
}

func (r queueRPC) activeContactTurn(ctx context.Context, thread string, idleBefore time.Time) harnessenv.WakeTurn {
	turn := harnessenv.ReadWakeTurnContext(ctx, thread, time.Now())
	if turn.State != harnessenv.TurnUnknown || !turn.ObservedAt.After(idleBefore) {
		return turn
	}
	latest := r.lastAppTurn(thread)
	if latest.ID != "" && latest.StartedAt != nil && latest.StartedAt.Before(turn.ObservedAt) {
		// A fresh rollout append and an independently observed active thread
		// corroborate the date even if the read-only process sees "interrupted".
		turn.ID, turn.StartedAt, turn.State = latest.ID, *latest.StartedAt, harnessenv.TurnInProgress
	}
	return turn
}

func (r queueRPC) threadContactEvidence(ctx context.Context, thread string, idleBefore time.Time) QueueContactEvidence {
	raw, err := r.call(32, "thread/read", map[string]any{"threadId": thread, "includeTurns": false})
	if err != nil {
		return QueueContactWait
	}
	var result struct {
		Thread struct {
			ID        string `json:"id"`
			UpdatedAt int64  `json:"updatedAt"`
			Status    struct {
				Type string `json:"type"`
			} `json:"status"`
		} `json:"thread"`
	}
	if json.Unmarshal(raw, &result) != nil || result.Thread.ID != thread {
		return QueueContactWait
	}
	// A separate read-only app server reports notLoaded even while the
	// desktop is working. The shared update timestamp carries the activity
	// in that case. An explicit active status always keeps the alert waiting.
	status := result.Thread.Status.Type
	updatedAt := result.Thread.UpdatedAt
	now := time.Now()
	turn := harnessenv.ReadWakeTurnContext(ctx, thread, now)
	if !turn.OpenToolCallAt.IsZero() {
		app := queueAppLifetime.Load().(func() harnessenv.WakeAppLifetime)()
		if turn.ActiveSince(time.Now(), idleBefore, app) {
			return QueueContactActive
		}
	}
	if status == "active" || (updatedAt > 0 && updatedAt > idleBefore.Unix()) {
		return QueueContactActive
	}
	if updatedAt > 0 && (status == "idle" || status == "notLoaded") {
		return QueueContactReady
	}
	return QueueContactWait
}

// SenderQueueState is the read-only observation of an exact input.
type SenderQueueState uint8

// Exact queue observations distinguish unknown state from presence or absence.
const (
	SenderQueueUnknown SenderQueueState = iota
	SenderQueuePending
	SenderQueueAbsent
)

// ObserveSenderQueueWake bounds the queue read and changes nothing in the app.
// Absence alone does not establish that the app started or consumed a turn.
func ObserveSenderQueueWake(ctx context.Context, binary, thread string, issuedAt time.Time) SenderQueueState {
	switch observeQueueDetailContext(ctx, binary, thread, issuedAt.Truncate(time.Second)).receipt {
	case "matched":
		return SenderQueuePending
	case "missing_or_dispatched":
		return SenderQueueAbsent
	default:
		return SenderQueueUnknown
	}
}
