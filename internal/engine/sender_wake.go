// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/wakeexec"
)

const senderWakeDelay = 10 * time.Minute

const (
	senderWakeOutcome = "wake.outcome"
	senderWakeDelayed = "wake.delayed"
	senderWakeQueued  = "wake.queued"
	senderWakeFailed  = "wake.turn_failed"
)

// Derived observations are scoped to a recipient binding and the exact
// messages covered by a successful input. Neither observing nor reporting
// a turn marks the source mail delivered.
type senderWakeWatch struct {
	fence           nativeContactFence
	cancel          context.CancelFunc
	items           map[uint64]*senderWakeReceipt
	turn            harnessenv.WakeTurn
	lastMailboxPoll time.Time
}

type senderWakeReceipt struct {
	offered, queued, started, behind time.Time
	queueObservation                 *wakeexec.QueueObservation
	turnID, probeBinary              string
	retained, delayed                bool
	checkedTurn                      string
	contactBusyAt                    time.Time
	queueUpdateSettled               bool
	failure                          harnessenv.WakeTurnCompletion
	last                             string
}

// SetSenderWakeAlertAfter is applied before serving. Zero uses the default.
func (e *Engine) SetSenderWakeAlertAfter(delay time.Duration) {
	e.senderWakeAlertAfter = delay
}

func (e *Engine) noteSenderWake(plan wakePlan, receipt senderWakeReceipt) {
	l := e.state.Agents[plan.agent]
	fence := plan.nativeContactFence()
	if e.wakeContext == nil || !e.acceptedContactMatches(fence, l) || !core.LooksLikeThreadID(fence.thread) {
		return
	}
	watch := e.senderWatch(l.ID, fence)
	for _, key := range plan.commandKeys {
		who, raw, _ := strings.Cut(strings.TrimPrefix(key, "mail:"), "\x00")
		id, _ := strconv.ParseUint(raw, 10, 64)
		m := e.state.Messages[id]
		if !strings.HasPrefix(key, "mail:") || who != l.ID || !e.senderWakeMail(l, m) || watch.items[id] != nil {
			continue
		}
		item := receipt
		watch.items[id] = &item
		e.projectSenderWake(watch, m, &item, time.Now())
	}
	if watch.cancel == nil && len(watch.items) != 0 {
		if e.senderWakeWatches == nil {
			e.senderWakeWatches = map[string]*senderWakeWatch{}
		}
		e.senderWakeWatches[l.ID] = watch
		e.startSenderWakeWatch(l.ID, watch)
	}
}

func (e *Engine) senderWatch(agent string, fence nativeContactFence) *senderWakeWatch {
	watch := e.senderWakeWatches[agent]
	if watch != nil && watch.fence == fence {
		return watch
	}
	if watch != nil && watch.cancel != nil {
		watch.cancel()
	}
	delete(e.senderWakeWatches, agent)
	return &senderWakeWatch{fence: fence, items: map[uint64]*senderWakeReceipt{}}
}

func (e *Engine) senderWakeMail(l *core.Agent, m *core.Message) bool {
	if m == nil || m.From == l.ID || m.State != core.MsgStatePending || m.Consumed || !e.mailBelongsTo(m, l) {
		return false
	}
	sender := e.state.Agents[m.From]
	return sender != nil && !sender.Retired() && !e.isTheHuman(m.From)
}

func (e *Engine) startSenderWakeWatch(agent string, watch *senderWakeWatch) {
	ctx, cancel := context.WithCancel(e.wakeContext)
	watch.cancel = cancel
	finish := e.startWakeWorker(agent, "sender-wake-outcome")
	go func() {
		defer finish()
		defer cancel()
		err := harnessenv.WatchWakeTurn(ctx, watch.fence.thread, func(turn harnessenv.WakeTurn) {
			e.observeSenderWake(ctx, agent, watch, turn)
		})
		if err != nil {
			slog.Debug("app rollout observation stopped", "agent", agent, "err", err)
		}
		_, _ = e.query(e.wakeContext, func() core.Result {
			if e.senderWakeWatches[agent] == watch {
				// Keep the last receipt projection. A later accepted input
				// can re-establish the observation route.
				watch.cancel = nil
				watch.turn.OpenToolCallAt = time.Time{}
			}
			return nil
		})
	}()
}

type senderQueueProbe struct {
	queued time.Time
	binary string
	ids    []uint64
}

func (e *Engine) observeSenderWake(
	ctx context.Context, agent string, watch *senderWakeWatch, turn harnessenv.WakeTurn,
) {
	res, err := e.query(ctx, func() core.Result {
		l := e.state.Agents[agent]
		if e.senderWakeWatches[agent] != watch || !e.acceptedContactMatches(watch.fence, l) {
			return nil
		}
		now := time.Now()
		watch.turn = turn
		e.recordCodexTurn(l, watch, now)
		e.usageTurnObserved(l, turn, now)
		probe := e.updateSenderWakeWatch(l, watch, now)
		e.usageFailureObserved(l, watch, now)
		e.considerAcceptedContact(agent, now)
		return core.Result{"probe": probe}
	})
	probe, _ := res["probe"].(senderQueueProbe)
	if err != nil || len(probe.ids) == 0 {
		return
	}
	state := wakeexec.ObserveSenderQueueWake(ctx, probe.binary, watch.fence.thread, probe.queued)
	latest := harnessenv.ReadWakeTurnContext(ctx, watch.fence.thread, time.Now())
	e.reportSenderQueueWake(ctx, agent, watch, turn, latest, probe, state)
}

func (e *Engine) updateSenderWakeWatch(l *core.Agent, watch *senderWakeWatch, now time.Time) senderQueueProbe {
	ids := make([]uint64, 0, len(watch.items))
	for id := range watch.items {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var probe senderQueueProbe
	for _, id := range ids {
		m := e.state.Messages[id]
		if !e.senderWakeMail(l, m) {
			delete(watch.items, id)
			continue
		}
		r := watch.items[id]
		e.projectSenderWake(watch, m, r, now)
		if e.observeSenderQueueReceipt(r, watch.turn, now) {
			// The queue adapter covers one pending item per thread. Check the
			// newest cohort once even if it represents many sends.
			if r.queued.After(probe.queued) {
				probe = senderQueueProbe{queued: r.queued, binary: r.probeBinary}
			}
			if r.queued.Equal(probe.queued) {
				probe.ids = append(probe.ids, id)
			}
		}
	}
	return probe
}

func (e *Engine) senderWakeDelay() time.Duration {
	if e.senderWakeAlertAfter > 0 {
		return e.senderWakeAlertAfter
	}
	return senderWakeDelay
}

func (e *Engine) observeSenderQueueReceipt(r *senderWakeReceipt, turn harnessenv.WakeTurn, now time.Time) bool {
	if !r.started.IsZero() || r.probeBinary == "" || r.queued.IsZero() {
		return false
	}
	return (turn.ID != r.checkedTurn && !turn.StartedAt.Before(r.offered)) ||
		(turn.State == harnessenv.TurnBetween && !r.delayed && now.Sub(r.offered) >= e.senderWakeDelay())
}

func (e *Engine) reportSenderQueueWake(
	ctx context.Context, agent string, watch *senderWakeWatch, turn, latest harnessenv.WakeTurn,
	probe senderQueueProbe, state wakeexec.SenderQueueState,
) {
	_, _ = e.query(ctx, func() core.Result {
		l := e.state.Agents[agent]
		if e.senderWakeWatches[agent] != watch || !e.acceptedContactMatches(watch.fence, l) {
			return nil
		}
		now := time.Now()
		for _, id := range probe.ids {
			m, r := e.state.Messages[id], watch.items[id]
			if r == nil || !r.started.IsZero() || !e.senderWakeMail(l, m) || !r.queued.Equal(probe.queued) {
				continue
			}
			r.checkedTurn = turn.ID
			if state == wakeexec.SenderQueueAbsent && !turn.StartedAt.Before(r.offered) && !turn.StartedAt.Before(m.SentAt) {
				// This dates the observed turn after the receipt. The
				// command route does not say who submitted that turn.
				r.started, r.delayed, r.turnID = turn.StartedAt, false, turn.ID
				r.captureFailure(latest, m.SentAt)
				e.recordLateCodexRefusalSender(l, m, r.failure, now)
				e.projectSenderWake(watch, m, r, now)
			}
			if state == wakeexec.SenderQueuePending && latest.State == harnessenv.TurnBetween {
				e.alertSenderWakeDelay(m, watch, r, now)
			}
		}
		return nil
	})
}

func (e *Engine) alertSenderWakeDelay(m *core.Message, watch *senderWakeWatch, r *senderWakeReceipt, now time.Time) {
	if r.delayed || now.Sub(r.offered) < e.senderWakeDelay() {
		return
	}
	r.delayed = true
	e.projectSenderWake(watch, m, r, now)
	e.coalesceEventWake(core.Event{
		Type: senderWakeDelayed, Agent: "dibs", To: m.From, Serial: m.Serial, TS: now,
		Data: map[string]any{"from": "dibs", "msg_type": "notice"},
	})
}

func (e *Engine) projectSenderWake(watch *senderWakeWatch, m *core.Message, r *senderWakeReceipt, now time.Time) {
	r.updateTurn(watch.turn, m.SentAt, e.recentWakeTurn(watch.turn, now))
	if r.failure.Outcome == core.CodexTurnModelRefusal {
		// Keep the receipt available in read_mail. The ledgered refusal alert
		// covers the sender once per streak, even when several messages woke it.
		e.settleSenderWakeQueue(m)
		return
	}
	text := r.description(e.senderWakeDelay())
	kind := senderWakeQueued
	switch {
	case r.failure.Failed():
		kind = senderWakeFailed
	case !r.started.IsZero():
		kind = senderWakeOutcome
	case r.delayed:
		kind = senderWakeDelayed
	case text == "" || (r.queueUpdateSettled && r.behind.IsZero()):
		e.settleSenderWakeQueue(m)
		return
	}
	if text != r.last {
		r.last = text
		e.replaceSenderWakeNotice(m, watch.fence, text, kind, r.behind, now)
		if kind == senderWakeFailed {
			e.coalesceEventWake(core.Event{
				Type: kind, Agent: "dibs", To: m.From, Serial: m.Serial, TS: now,
				Data: map[string]any{"from": "dibs", "msg_type": "notice"},
			})
		}
	}
}

func (r *senderWakeReceipt) updateTurn(turn harnessenv.WakeTurn, sent time.Time, active bool) {
	if r.started.IsZero() && r.turnID != "" && turn.ID == r.turnID &&
		!turn.StartedAt.Before(r.offered) && !turn.StartedAt.Before(sent) {
		r.started, r.delayed = turn.StartedAt, false
	}
	r.captureFailure(turn, sent)
	if turn.State == harnessenv.TurnBetween && !r.behind.IsZero() {
		r.queueUpdateSettled = true
	}
	r.behind = time.Time{}
	if active && r.started.IsZero() {
		r.behind = turn.StartedAt
	}
}

func (r *senderWakeReceipt) captureFailure(turn harnessenv.WakeTurn, sent time.Time) {
	if r.turnID == "" || r.failure.Failed() {
		return
	}
	for _, completion := range turn.Completed {
		if completion.ID == r.turnID && completion.Failed() && !completion.StartedAt.IsZero() &&
			!completion.StartedAt.Before(r.offered) && !completion.StartedAt.Before(sent) {
			r.started, r.delayed, r.failure = completion.StartedAt, false, completion
			return
		}
	}
}

func (r senderWakeReceipt) description(delay time.Duration) string {
	if r.failure.Failed() {
		reason := codexFailureLabel(string(r.failure.Outcome))
		return "turn failed (" + reason + ") at " + wakeTime(r.failure.CompletedAt)
	}
	if !r.started.IsZero() {
		return "turn started at " + wakeTime(r.started)
	}
	if r.delayed {
		return "not started after " + delay.String()
	}
	var text string
	if r.retained {
		text = "covered by an already queued wake"
		if !r.queued.IsZero() {
			text = "covered by the wake queued at " + wakeTime(r.queued)
		}
	}
	if !r.behind.IsZero() {
		busy := "queued behind a running turn since " + wakeTime(r.behind)
		if text == "" {
			return busy
		}
		text += ". " + busy
	}
	return text
}

func wakeTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func senderWakeNotice(n notice) bool {
	return routineSenderWakeReport(n) || n.Kind == senderWakeDelayed ||
		n.Kind == senderWakeFailed || n.Kind == senderUsageWake
}

// Successful and in-progress delivery reports are for explicit reads. The
// delay, failure and usage-limit receipts still reach the sender as news.
func routineSenderWakeReport(n notice) bool {
	return n.Kind == senderWakeOutcome || n.Kind == senderWakeQueued
}

func (e *Engine) senderWakeNoticeObsolete(agent string, n notice, m *core.Message) bool {
	owner := e.state.Agents[agent]
	if n.Delivered || m == nil || m.From != agent || owner == nil || n.Msg < owner.CreatedSerial {
		return true
	}
	recipient := e.state.Agents[n.WakeRecipient]
	if !e.mailBelongsTo(m, recipient) || recipient.Retired() || recipient.CreatedSerial != n.WakeBinding.created ||
		!recipient.SessionIsCurrent(n.WakeBinding.session) || threadIDOf(recipient) != n.WakeBinding.thread {
		return true
	}
	return n.Kind != senderWakeOutcome && n.Kind != senderWakeFailed && n.Kind != senderUsageWake &&
		(m.State != core.MsgStatePending || m.Consumed)
}

type senderWakeTurnGroup struct {
	recipient string
	started   time.Time
	usage     string
}

func (n notice) senderWakeTurnGroup() (senderWakeTurnGroup, bool) {
	if n.Kind == senderUsageWake {
		_, text, _ := strings.Cut(n.Text, ": ")
		return senderWakeTurnGroup{recipient: n.WakeRecipient, usage: text}, true
	}
	group := senderWakeTurnGroup{recipient: n.WakeRecipient, started: n.WakeBehind}
	return group, n.Kind == senderWakeQueued && !n.WakeBehind.IsZero()
}

func (e *Engine) settleSenderWakeQueue(m *core.Message) {
	for i := range e.notices[m.From] {
		n := &e.notices[m.From][i]
		if n.Msg == m.Serial && n.Kind == senderWakeQueued {
			n.Delivered = true
		}
	}
}

func (e *Engine) replaceSenderWakeNotice(
	m *core.Message, binding nativeContactFence, text, kind string, behind, now time.Time,
) {
	if e.nudgeOwnsCallerOutcome(m.To, m.From) {
		return // the explicit caller receives one nudge outcome, not this duplicate
	}
	if previous := e.notices[m.From]; len(previous) != 0 {
		e.notices[m.From] = slices.DeleteFunc(previous, func(n notice) bool {
			return n.Msg == m.Serial && senderWakeNotice(n)
		})
	}
	e.pushNoticeEntry(m.From, notice{
		Msg: m.Serial, Serial: m.Serial, Text: fmt.Sprintf("Message #%d: %s", m.Serial, text),
		Kind: kind, Blocking: kind == senderWakeDelayed || kind == senderWakeFailed, At: now, WakeBehind: behind,
		WakeRecipient: m.To, WakeBinding: binding,
	})
}

// A transient update is owned by the sender that received it. Its envelope
// can leave retention earlier than the bounded notice cache.
func (e *Engine) ackSenderWakeNotice(
	op *core.Op, actor *core.Agent, process harnessenv.SessionProcess, now time.Time,
) (core.Result, error, bool) {
	if actor == nil || op.Kind != core.OpAckMessage || op.NotifyThroughSerial != 0 ||
		op.MsgSerial < actor.CreatedSerial {
		return nil, nil, false
	}
	id := op.MsgSerial
	if m := e.state.Messages[id]; m != nil && (m.From != actor.ID || (m.Expecting() && m.Terminal())) {
		return nil, nil, false
	}
	for _, n := range e.notices[actor.ID] {
		if n.Msg == id && senderWakeNotice(n) {
			if err := e.noteAuthenticatedContact(actor, process, now); err != nil {
				return nil, err, true
			}
			e.clearNoticesFor(actor.ID, id)
			return core.Result{"ok": true, "msg_serial": id}, nil, true
		}
	}
	return nil, nil, false
}

func (e *Engine) trimSenderWakeWatches() {
	for agent, watch := range e.senderWakeWatches {
		l := e.state.Agents[agent]
		if e.acceptedContactMatches(watch.fence, l) {
			for id := range watch.items {
				if !e.senderWakeMail(l, e.state.Messages[id]) {
					delete(watch.items, id)
				}
			}
			// Mail awareness settles delivery receipts, not account health.
			// Even one failed turn may hold usage-limited input. Keep the
			// event-driven observer until a newer success settles that report,
			// rather than dropping it while the recipient is still working.
			report := e.codexTurnReport(l)
			if len(watch.items) != 0 || report != nil && report.Failures != 0 {
				continue
			}
		}
		if watch.cancel != nil {
			watch.cancel()
		}
		delete(e.senderWakeWatches, agent)
	}
}

func (e *Engine) runningSenderWakeTurn(l *core.Agent, now time.Time) harnessenv.WakeTurn {
	if l != nil {
		if w := e.senderWakeWatches[l.ID]; w != nil && e.acceptedContactMatches(w.fence, l) {
			turn := w.turn
			if w.cancel == nil {
				turn.OpenToolCallAt = time.Time{} // a lost observer cannot extend stale evidence indefinitely
			}
			if e.recentWakeTurn(turn, now) {
				return turn
			}
		}
	}
	return harnessenv.WakeTurn{}
}

func (e *Engine) deferAppContactForTurn(l *core.Agent, m *core.Message, turn harnessenv.WakeTurn, now time.Time) bool {
	if !e.recentWakeTurn(turn, now) {
		return false
	}
	e.noteAppContactTurn(l, m, turn, now)
	return true
}

func (e *Engine) noteAppContactTurn(l *core.Agent, m *core.Message, turn harnessenv.WakeTurn, now time.Time) {
	text := "queued behind a running turn since " + wakeTime(turn.StartedAt)
	if w := e.senderWakeWatches[l.ID]; w != nil {
		if r := w.items[m.Serial]; r != nil {
			if r.contactBusyAt.Equal(turn.StartedAt) {
				return
			}
			r.contactBusyAt = turn.StartedAt
			w.turn = turn
			e.projectSenderWake(w, m, r, now)
			return
		}
	}
	e.replaceSenderWakeNotice(m, nativeContactFence{
		created: l.CreatedSerial, session: wakeSessionOf(l), thread: threadIDOf(l),
	}, text, senderWakeQueued, turn.StartedAt, now)
}

func (e *Engine) noteQueuedSenderWake(plan wakePlan, o wakeexec.QueueObservation) {
	if e.wakeContext == nil || plan.host != "" || (o.Admission != "accepted" && o.Admission != "retained") {
		return
	}
	offered := o.IssuedAt
	if o.Admission == "retained" || offered.IsZero() {
		offered = o.At
	}
	var turn harnessenv.WakeTurn
	if o.Admission == "retained" && o.Pending == "pending" && !o.IssuedAt.IsZero() {
		turn = harnessenv.ReadWakeTurnContext(e.wakeContext, plan.thread, time.Now())
	}
	_, _ = e.query(e.wakeContext, func() core.Result {
		e.noteSenderWake(plan, senderWakeReceipt{
			offered: offered, queued: o.IssuedAt, retained: o.Admission == "retained", probeBinary: o.ProbeBinary,
			queueObservation: &o,
		})
		e.noteRetainedSenderWake(plan, o, turn)
		return nil
	})
}

func (r senderWakeReceipt) view(delay time.Duration, now time.Time) core.Result {
	outcome := r.description(delay)
	if outcome == "" {
		return nil
	}
	v := core.Result{"thread_state": "unknown"}
	if o := r.queueObservation; o != nil {
		v = queueWakeDetails(*o, now)
	}
	v["scope"], v["outcome"] = "message", outcome
	if r.failure.Failed() {
		v["outcome"] = "turn_failed:" + string(r.failure.Outcome)
		v["turn_failed_at"] = r.failure.CompletedAt.UTC()
	}
	if r.retained {
		if !r.queued.IsZero() {
			v["covered_by_queued_wake_at"] = r.queued.UTC()
		}
	}
	if !r.started.IsZero() {
		v["turn_started_at"] = r.started.UTC()
		if r.queueObservation != nil {
			v["pending"] = "unknown"
		}
	}
	if !r.behind.IsZero() {
		v["queued_behind_turn_since"] = r.behind.UTC()
	}
	if r.delayed {
		v["not_started_after_seconds"] = int64(delay / time.Second)
	}
	return v
}

func (e *Engine) noteRetainedSenderWake(plan wakePlan, o wakeexec.QueueObservation, turn harnessenv.WakeTurn) {
	if turn.State != harnessenv.TurnBetween {
		return
	}
	l := e.state.Agents[plan.agent]
	watch := e.senderWakeWatches[plan.agent]
	if watch == nil || watch.fence != plan.nativeContactFence() || !e.acceptedContactMatches(watch.fence, l) ||
		watch.turn.ObservedAt.After(turn.ObservedAt) {
		return
	}
	// A later positive admission observation is the other event that can
	// find a previously queued item still pending. Use its observed time.
	for id, r := range watch.items {
		m := e.state.Messages[id]
		if r.queued.Equal(o.IssuedAt) && r.started.IsZero() && e.senderWakeMail(l, m) {
			e.alertSenderWakeDelay(m, watch, r, o.At)
		}
	}
}

func (e *Engine) senderWakeView(l *core.Agent, m *core.Message, now time.Time) core.Result {
	if l == nil || m == nil || m.To != l.ID {
		return nil
	}
	if view := e.usageWakeMessageView(l, m); view != nil {
		return view
	}
	watch := e.senderWakeWatches[l.ID]
	if watch != nil && e.acceptedContactMatches(watch.fence, l) {
		if receipt := watch.items[m.Serial]; receipt != nil {
			view := receipt.view(e.senderWakeDelay(), now)
			poll := watch.pollAfterQueue(receipt, now, e.recentWakeTurn(watch.turn, now))
			if view != nil && !poll.IsZero() && e.senderWakeMail(l, m) {
				view["outcome"] = senderMailboxPollAdvice(poll)
				view["last_mailbox_poll_at"] = poll.UTC()
			} else if view != nil && !receipt.behind.IsZero() && !receipt.delayed {
				view["outcome"] = fmt.Sprint(view["outcome"]) + e.senderToolWaitNote(l.ID, receipt.behind, now)
			}
			return view
		}
	}
	return nil
}

// Only a successful authenticated mailbox read proves a poll. Reuse the
// existing watch's binding fence and discard the evidence with that watch.
func (e *Engine) noteSenderMailboxPoll(l *core.Agent, now time.Time) {
	if w := e.senderWakeWatches[l.ID]; w != nil && e.acceptedContactMatches(w.fence, l) {
		w.lastMailboxPoll = now
	}
}

func (w *senderWakeWatch) pollAfterQueue(r *senderWakeReceipt, now time.Time, active bool) time.Time {
	poll := w.lastMailboxPoll
	if r == nil || r.queued.IsZero() || now.Sub(r.queued) < time.Hour || r.behind.IsZero() ||
		!active || !r.behind.Equal(w.turn.StartedAt) || poll.Before(w.turn.StartedAt) ||
		poll.After(now) || now.Sub(poll) >= contactActivityGrace {
		return time.Time{}
	}
	return poll
}

func (e *Engine) senderNoticeMailboxPoll(n notice, now time.Time) time.Time {
	w := e.senderWakeWatches[n.WakeRecipient]
	if w == nil || e.state == nil || w.fence != n.WakeBinding ||
		!e.acceptedContactMatches(w.fence, e.state.Agents[n.WakeRecipient]) {
		return time.Time{}
	}
	return w.pollAfterQueue(w.items[n.Msg], now, e.recentWakeTurn(w.turn, now))
}

func senderMailboxPollAdvice(poll time.Time) string {
	return "available on the recipient's next inbox poll (last poll " + poll.UTC().Format("15:04") + " UTC)"
}

func senderQueuedNotice(group senderWakeTurnGroup, serials []string, poll time.Time, first string) string {
	if group.usage != "" {
		return fmt.Sprintf("%s to %s: %s", strings.Join(serials, ", "), group.recipient, group.usage)
	}
	if !poll.IsZero() {
		return fmt.Sprintf("%s to %s: %s", strings.Join(serials, ", "), group.recipient, senderMailboxPollAdvice(poll))
	}
	if len(serials) > 1 {
		return fmt.Sprintf("%d messages to %s are queued behind a running turn since %s (%s)",
			len(serials), group.recipient, wakeTime(group.started), strings.Join(serials, ", "))
	}
	return first
}
