// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/wakeexec"
)

// Allow one short observation window before calling a retained queue item
// stale. The display window has no effect on admission or wake retries.
const queueObservationFreshFor = 10 * time.Second

type queueWakeRecord struct {
	thread        string
	createdSerial uint64
	observation   wakeexec.QueueObservation
}

func (e *Engine) decorateQueueWake(row map[string]any, agent *core.Agent, now time.Time) {
	if e.decorateVouchedContact(row, agent) {
		return
	}
	if view := e.queueWakeView(agent, now); view != nil {
		row["queue_wake"] = view
	}
	if e.decorateExitedRegistration(row, agent) {
		return
	}
	if advice := e.unavailableAppBindingAdvice(agent); advice != "" {
		// An active lease reports current contact even if the wake route is unavailable.
		if agent.Sleeping() || agent.Status == core.StatusArchived {
			row["status"] = core.StatusUnreachable
		}
		row["wake"] = advice
		delete(row, "resumable")
		return
	}
	if agent != nil && e.appBindings[agent.ID].reason == "waiting-thread-open" {
		row["app_wait_reason"] = "waiting for its thread to be opened"
	}
}

// Mutating calls return the fold's board, while Board() builds its own view.
// Both projections must expose the same derived queue observation.
func (e *Engine) decorateBoardQueueWakes(board core.Result, now time.Time) {
	e.decorateAppBindings(board)
	rows, _ := board["agents"].([]map[string]any)
	for _, row := range rows {
		id, _ := row["id"].(string)
		agent := e.state.Agents[id]
		e.decorateQueueWake(row, agent, now)
		if model := e.antigravityModelView(agent, now); model != nil {
			row["antigravity_wake"] = model
		}
	}
}

// Callback from the actual command route, off the writer. Only plan values
// cross this boundary. The view checks the current incarnation and session.
func (e *Engine) noteQueueObservation(plan wakePlan, agent string, observation wakeexec.QueueObservation) {
	e.wakers.mu.Lock()
	defer e.wakers.mu.Unlock()
	if plan.queueEpoch != e.wakers.queueEpoch.Load() {
		return
	}
	if e.wakers.queueObserved == nil {
		e.wakers.queueObserved = map[string]queueWakeRecord{}
	}
	if old := e.wakers.queueObserved[agent]; old.observation.At.After(observation.At) {
		return
	}
	e.wakers.queueObserved[agent] = queueWakeRecord{plan.thread, plan.createdSerial, observation}
	// This observation preceded admission. When admission added a new input,
	// only a later observation can describe what the app did with that input.
	if observation.Admission == "retained" || observation.Admission == "deferred" {
		e.wakers.noteAppBoardTurnLocked(agent, plan.nativeContactFence(), observation.TurnActivity,
			observation.LastTurnStartedAt)
	}
}

func (e *Engine) noteUnconfirmedQueueRecovery(l *core.Agent, plan wakePlan) {
	e.wakers.mu.Lock()
	defer e.wakers.mu.Unlock()
	r := e.wakers.queueObserved[l.ID]
	if r.createdSerial == l.CreatedSerial && r.thread == plan.thread && r.observation.Recovery &&
		r.observation.At.Equal(plan.queueOutcome.At) {
		r.observation.RecoveryUnconfirmed = true
		e.wakers.queueObserved[l.ID] = r
	}
}

func (e *Engine) interruptedQueueWorkHint(l *core.Agent) string {
	if !e.queueWakeEligible(l) {
		return ""
	}
	e.wakers.mu.Lock()
	r := e.wakers.queueObserved[l.ID]
	e.wakers.mu.Unlock()
	if r.createdSerial != l.CreatedSerial || r.thread != threadIDOf(l) || !r.observation.RecoveryUnconfirmed {
		return ""
	}
	seen, _ := e.evidenceWithSource(l, false)
	if seen.After(r.observation.At) {
		return ""
	}
	return interruptedQueueHint
}

// No I/O at board or send time. This is the last adapter observation, with its
// age, never a fresh queue claim. The headless list interface supplies no state
// of the app's running turn; only an explicit missing rollout marks it gone. Thread/item IDs
// remain private, and another machine's route cannot inherit a local receipt.
func (e *Engine) queueWakeView(agent *core.Agent, now time.Time) core.Result {
	if !e.queueWakeEligible(agent) {
		return nil
	}
	if u := e.currentUsageWake(agent); u != nil && u.view != nil {
		v := copyUsageView(u.view)
		v["scope"] = "agent"
		return v
	}
	e.wakers.mu.Lock()
	cmd := e.wakers.byHarness[wakeHarness(agent)]
	r, found := e.wakers.queueObserved[agent.ID]
	e.wakers.mu.Unlock()
	if !isQueuingArgv(cmd.argv) && !isQueuingArgv(cmd.fallback) {
		return nil
	}
	if !found || r.createdSerial != agent.CreatedSerial || r.thread != threadIDOf(agent) {
		v := core.Result{
			"admission": "unconfirmed", "pending": "unknown", "thread_state": "unknown", "age_source": "unknown",
		}
		e.decorateCodexTurnFailure(v, agent)
		return v
	}
	v := queueWakeDetails(r.observation, now)
	if r.observation.Pending == "pending" {
		if now.Sub(r.observation.At) >= queueObservationFreshFor {
			v["pending"] = "stale"
		}
		if r.observation.Admission == "retained" && !r.observation.IssuedAt.IsZero() {
			e.decorateRetainedQueueView(v, agent, r.observation, now)
		}
	}
	e.decorateCodexTurnFailure(v, agent)
	return v
}

// A later start or finishing hook makes the retained snapshot historical.
// Keep the timestamps for diagnosis without claiming that the turn took that
// particular input. A queue snapshot taken after the turn is still evidence.
func (e *Engine) decorateRetainedQueueView(
	view core.Result, agent *core.Agent, observation wakeexec.QueueObservation, now time.Time,
) {
	turn := e.retainedQueueTurn(agent)
	hook := e.currentDibsTurn(agent).finishingHookAt
	cutoff := observation.At
	if observation.IssuedAt.After(cutoff) {
		cutoff = observation.IssuedAt
	}

	started := turn.StartedAt.After(cutoff) && !turn.StartedAt.After(now)
	finished := hook.After(cutoff) && !hook.After(now)
	if started || finished {
		view["scope"] = "previous"
		clearQueuePending(view)
		if started {
			view["turn_started_at"] = turn.StartedAt
		}
		if finished {
			view["finishing_hook_at"] = hook
		}
		return
	}
	if recentWakeTurn(turn, now) && turn.StartedAt.After(observation.IssuedAt) {
		view["pending"] = "behind_running_turn"
	}
}

func clearQueuePending(view core.Result) {
	delete(view, "pending")
	delete(view, "wake_age_seconds")
	delete(view, "receipt_age_seconds")
	delete(view, "age_source")
}

func queueWakeDetails(o wakeexec.QueueObservation, now time.Time) core.Result {
	v := core.Result{"thread_state": "unknown", "age_source": "unknown"}
	if o.ThreadState != "" {
		v["thread_state"] = o.ThreadState
	}
	if o.ThreadSource != "" {
		v["thread_source"] = o.ThreadSource
	}
	if o.Delivery != "" {
		v["native_delivery"] = o.Delivery
	}
	v["admission"], v["pending"] = o.Admission, o.Pending
	v["observed_at"], v["observation_age_seconds"] = o.At, elapsedSeconds(o.At, now)
	if !o.IssuedAt.IsZero() {
		v["issued_at"] = o.IssuedAt
		v["wake_age_seconds"], v["age_source"] = elapsedSeconds(o.IssuedAt, now), o.AgeSource
	}
	if !o.ReceiptAt.IsZero() {
		v["retained_receipt_at"] = o.ReceiptAt
		v["receipt_age_seconds"] = elapsedSeconds(o.ReceiptAt, now)
	}
	if o.RecoveryUnconfirmed {
		v["hint"] = interruptedQueueHint
	}
	return v
}

func (e *Engine) queueWakeEligible(agent *core.Agent) bool {
	return agent != nil && !agent.Retired() && !invitedAgent(agent) && e.remoteHostOf(agent) == "" &&
		surfaceOf(agent) == harnessenv.ChatGPTApp && threadIDOf(agent) != ""
}

// Send precedes background delivery. A native-capable route with no native
// receipt yet is an attempt, not a queue observation. Keep a prior native
// outcome (including cold fallback) explicitly historical, but do not let an
// older queue observation describe the route this send is about to attempt.
func (e *Engine) sendQueueWakeView(agent *core.Agent, message *core.Message, now time.Time) core.Result {
	if view := e.senderWakeView(agent, message, now); view != nil {
		return view
	}
	v := e.queueWakeView(agent, now)
	if v != nil && (v["observed_at"] != nil || v["turn_failed_at"] != nil) {
		v["scope"] = "previous"
		// Staleness belongs to the board's earlier observation. A receipt
		// for this send can retain its timestamp without importing its status.
		if v["pending"] == "stale" {
			clearQueuePending(v)
		}
	}
	if v == nil || v["thread_state"] == "gone" || v["native_delivery"] != nil || v["turn_failed_at"] != nil ||
		message == nil || message.To != agent.ID ||
		e.sendWakeCauseNote(agent, message) != "" || !e.nativeAppRoute(agent) ||
		!slices.Contains(e.freshCommandKeys(agent.ID, now), "mail:"+noticeKey(agent.ID, message.Serial)) {
		return v
	}
	return core.Result{
		"native_delivery": "in_progress", "admission": "unconfirmed", "pending": "unknown",
		"thread_state": "unknown", "age_source": "unknown", "scope": "message",
	}
}

func elapsedSeconds(at, now time.Time) int64 { return max(0, int64(now.Sub(at)/time.Second)) }

func queueFallbackDelivery(out *wakeexec.NativeOutcome) string {
	switch {
	case out == nil:
		return ""
	case out.DirectInputUnavailable():
		return wakeexec.QueueOnly
	case out.Disposition == "unloaded":
		return "queued_unloaded"
	case out.Disposition == "native_failed":
		return "queued_native_failed"
	default:
		return ""
	}
}

// nativeAcceptedNote says how old the observation is when it is not fresh:
// it can be hours old and about an earlier message. "Last native app notice:
// accepted" from a five-hour-old observation read as this send's outcome,
// while this send's own wake had failed (agenxy-design, 2026-10-22).
func nativeAcceptedNote(delivery string, v core.Result) string {
	if age, ok := v["observation_age_seconds"].(int64); ok {
		if ago := waitedFor(time.Unix(0, 0), time.Unix(age, 0)); ago != "" {
			return "Last native app notice: " + delivery + ", " + ago +
				" ago, before this message; app acceptance does not confirm read mail."
		}
	}
	return "Last native app notice: " + delivery + "; app acceptance does not confirm read mail."
}

func queueWakeNote(v core.Result) string {
	if v == nil {
		return ""
	}
	if outcome, _ := v["outcome"].(string); strings.HasPrefix(outcome, "turn_failed:") {
		if v["scope"] == "previous" {
			return "A prior Codex turn failed (" + codexFailureLabel(outcome) + ") before this message."
		}
		return "The observed Codex turn failed (" + codexFailureLabel(outcome) + ")."
	}
	if v["thread_state"] == "gone" {
		source, _ := v["thread_source"].(string)
		return wakeexec.QueueUnavailableReason(source) + " No automatic retry will run for this binding. " +
			"Mail remains in the mailbox; bind this agent from an existing app thread."
	}
	if v["admission"] == "deferred" {
		return "App queue observation unavailable. A recent receipt deferred this wake. " +
			"Unread mail remains eligible when another delivery event arrives."
	}
	if delivery, ok := v["native_delivery"].(string); ok && v["pending"] != "stale" {
		return nativeQueueWakeNote(delivery, v)
	}
	text := "App queue admission: " + fmt.Sprint(v["admission"]) +
		"; last pending observation: " + fmt.Sprint(v["pending"]) + "."
	if age, ok := v["observation_age_seconds"].(int64); ok {
		text += fmt.Sprintf(" Observed %ds ago.", age)
	}
	if age, ok := v["wake_age_seconds"].(int64); ok {
		text += fmt.Sprintf(" Wake age: %ds (%s).", age, v["age_source"])
	} else {
		text += " Wake age: unknown."
	}
	if age, ok := v["receipt_age_seconds"].(int64); ok {
		text += fmt.Sprintf(" Last retained queue receipt: %ds ago.", age)
	}
	return text + " Thread state: unknown. Queue admission does not confirm a started turn or read mail."
}

func codexFailureLabel(outcome string) string {
	return strings.ReplaceAll(strings.TrimPrefix(outcome, "turn_failed:"), "_", " ")
}

func nativeQueueWakeNote(delivery string, v core.Result) string {
	switch delivery {
	case "in_progress":
		return "Direct delivery in progress; check the board for the outcome. " +
			"App acceptance and read mail are not yet confirmed."
	case wakeexec.QueueOnly:
		if v["admission"] == "accepted" || v["admission"] == "retained" {
			return "Last wake queued in the ChatGPT app. Direct input was unavailable. " +
				"The app can start the thread's next turn from the queue. " +
				"Queue admission does not confirm a started turn or read mail."
		}
		return "Direct input was unavailable in the ChatGPT app. Queue admission was not confirmed."
	case "queued_native_failed":
		return "Native input was not sent; cold queue admission: " + fmt.Sprint(v["admission"]) +
			". Queue admission does not confirm a started turn or read mail."
	case "queued_unloaded":
		if v["admission"] == "accepted" || v["admission"] == "retained" {
			return "Thread not loaded in the app; queued until opened. " +
				"Queue admission does not confirm a started turn or read mail."
		}
		return "Thread not loaded in the app; queue admission not confirmed."
	case "accepted", "started", "steered":
		return nativeAcceptedNote(delivery, v)
	case "settled":
		return "Last native app notice was cancelled because its mail was already handled or its identity closed."
	case "turns_ended":
		return "Native retries are held after repeated early app failures. New mail can try again."
	default:
		return "Last native app input not confirmed; no automatic retry or queue fallback."
	}
}
