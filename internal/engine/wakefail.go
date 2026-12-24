// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

// Telling the agent that is waiting that the board could not wake the one it
// is waiting on.
//
// A FAILED WAKE WAS A LOG LINE, AND ONLY A LOG LINE. k7-dev sent two requests to
// two Codex workers; every wake failed, because Codex refused to run in a
// directory that was not a git repository. The daemon knew precisely what had
// happened and wrote it at WARN into dibd.log, which no agent can read. The
// sender's await_events showed no wake and no failure, both requests sat
// pending, doctor went on claiming "a wake either runs or reports why", and
// after the third failure the board quietly stopped trying. It reported why to
// nobody who was waiting.
//
// the maintainer's rule: an agent that is not archived is live and is woken when needed,
// and when the board cannot wake it, whoever is waiting on it is told, rather
// than left to read silence as progress. The channel already exists for exactly
// this, "something happened that you could not have inferred": a notice, which
// reaches the sender through its own digest and wakes it if the operator asked
// notices to.
//
// WHAT THE NOTICE LEAVES OUT: the recipient's wake command. It names the
// recipient's thread, and fixing it belongs to whoever runs the board, who has
// the exact command in dibd.log and on the row. The sender needs to know its
// message has not been seen and that it is still owed; nothing more is theirs.

// wakeFailNotice records, per waiting message, how much its sender has been
// told, so a retrying wake does not repeat itself: once when the wake first
// fails, and once more if the board gives up, which is a different fact.
const (
	toldFailing = 1
	toldStopped = 2
)

// reportWakeFailure tells the agents waiting on this one that the board could
// not wake it. Called from the goroutine that ran the wake, which holds no
// lock, so it can post to the loop.
func (e *Engine) reportWakeFailure(agent string) {
	_, _ = e.query(context.Background(), func() core.Result {
		e.reportWakeFailureDecision(agent, time.Now())
		return core.Result{}
	})
}

// reportWakeFailureDecision is the report, on the loop, split so a test can
// reach it without a process.
func (e *Engine) reportWakeFailureDecision(agent string, now time.Time) {
	e.wakers.mu.Lock()
	gaveUp := e.spawnGivenUp(agent)
	goneReason := e.queueUnavailableReasonLocked(e.state.Agents[agent])
	fails := e.wakers.fails[agent]
	e.wakers.mu.Unlock()
	for _, m := range e.state.Inbox(agent) {
		if m.From == "" || m.From == agent || !m.Expecting() ||
			(m.State != core.MsgStatePending && m.State != core.MsgStateDelivered) {
			continue
		}
		want, text := toldFailing, fmt.Sprintf("the board tried to wake %q for your %s #%d and "+
			"the wake failed, so it has not seen it yet. It is still in %s's inbox and is "+
			"read at its next activation; the board will try again", agent, m.Type, m.Serial, agent)
		if gaveUp {
			want, text = toldStopped, fmt.Sprintf("the board has stopped trying to wake %q: "+
				"its wake failed %d times in a row. Your %s #%d waits in its inbox until it is "+
				"next active, or until whoever runs this board fixes how it is woken",
				agent, fails, m.Type, m.Serial)
		}
		if goneReason != "" {
			want, text = toldStopped, fmt.Sprintf("the board cannot wake %q. %s "+
				"No automatic retry will run for this binding. Your %s #%d remains in its inbox; "+
				"bind the agent from an existing app thread to restore delivery", agent, goneReason, m.Type, m.Serial)
		}
		key := agent + "\x00" + strconv.FormatUint(m.Serial, 10)
		e.wakers.mu.Lock()
		already := e.wakers.failTold[key]
		if already < want {
			if e.wakers.failTold == nil {
				e.wakers.failTold = map[string]int{}
			}
			e.wakers.failTold[key] = want
		}
		e.wakers.mu.Unlock()
		if already >= want {
			continue
		}
		e.pushNoticeFor(m.From, text, e.state.Serial, m.Serial, now)
	}
}

// forgetWakeFailures clears what senders were told about this agent, when a
// wake for it finally works: the next failure is news again. Caller holds no
// lock.
func (e *Engine) forgetWakeFailures(agent string) {
	e.wakers.mu.Lock()
	defer e.wakers.mu.Unlock()
	prefix := agent + "\x00"
	for k := range e.wakers.failTold {
		if len(k) > len(prefix) && k[:len(prefix)] == prefix {
			delete(e.wakers.failTold, k)
		}
	}
}

func (e *Engine) decorateWakeStatus(row map[string]any, l *core.Agent) {
	e.decorateJoinedWake(row, l)
	if w := e.wakeStatusOf(l.ID); w != "" {
		row["wake"] = w
	}
	if e.localAntigravity(l) {
		row["antigravity_wake_bound"] = e.antigravityBinding(l) != 0
	} else if e.remoteHostOf(l) != "" && antigravityHarness(l) {
		row["antigravity_wake_bound"] = joinedAntigravityBinding(l) != 0
	}
}

// wakeStatusOf is what the board row says about reaching this agent: "" when
// nothing is wrong. The row is where the person running the board looks, and
// until this it showed a worker as active while every wake for it was failing.
func (e *Engine) wakeStatusOf(agent string) string {
	e.wakers.mu.Lock()
	goneReason := e.queueUnavailableReasonLocked(e.state.Agents[agent])
	e.wakers.mu.Unlock()
	if goneReason != "" {
		return "gone. " + goneReason + " Bind this agent from an existing app thread."
	}
	if l := e.state.Agents[agent]; l != nil && e.remoteHostOf(l) == "" &&
		!invitedAgent(l) && harnessenv.PendingAppOpen(threadIDOf(l)) {
		return "queued; waiting briefly for the background app open/restore lock"
	}
	if l := e.state.Agents[agent]; e.localAntigravity(l) && e.antigravityBinding(l) == 0 {
		return antigravityUnbound
	}
	if invitedAgent(e.state.Agents[agent]) {
		return "pull-only (invited cloud agent)"
	}
	e.wakers.mu.Lock()
	defer e.wakers.mu.Unlock()
	switch n := e.wakers.fails[agent]; {
	case n >= spawnFailureCap:
		return "stopped: " + strconv.Itoa(n) + " wakes failed in a row; see dibd.log for the command"
	case n > 0:
		return "failing: the last wake did not run; see dibd.log for the command"
	}
	return ""
}

// runWakeAndReport runs one wake and settles what its outcome means for the
// agents waiting: on success their failure history is cleared, on failure they
// are told. Returns whether the wake worked.
//
// ONE PLACE, and that is the point of it existing. Both wake goroutines, the
// first attempt and the retry, used to carry their own copy of the success
// bookkeeping, and the first version of this change added the failure report
// to each copy. A test drives one of them. A copy that only the untested
// goroutine reaches is exactly how #245 shipped a feature called from nowhere,
// so there is no copy: both call this.
func (e *Engine) runWakeAndReport(cmd wakePlan, agent string) bool {
	return e.runWakeAndReportPlan(&cmd, agent)
}

func (e *Engine) runWakeAndReportPlan(cmd *wakePlan, agent string) (accepted bool) {
	if cmd.nudge != nil {
		defer func() { e.finishNudgeAttempt(*cmd, accepted) }()
	}
	if cmd.usageProbe {
		defer func() { e.finishUsageWakeAttempt(*cmd, accepted) }()
	}
	started := time.Now()
	cmd.trackOffer = true
	written := false
	cmd.socketWritten = &written
	if cmd.agent != "" && cmd.host == "" {
		stamp := e.wakeStamp(agent)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		fresh, keys, err := e.refreshWakePlan(ctx, *cmd)
		cancel()
		if err != nil {
			e.reportWakeFailure(agent)
			return false
		}
		if fresh == "" {
			// Nothing was delivered, and no turn was started. Settled rather
			// than failed: a retry must not resurrect the captured old text.
			e.releaseWake(agent, stamp)
			e.clearWakeAttempts(agent)
			e.forgetWakeFailures(agent)
			return true
		}
		cmd.commandKeys = keys
		if !cmd.commandDelivery() {
			cmd.notice = fresh // never copy private mail into command argv
		}
	}
	cmd.usageAttempted = cmd.usageProbe || cmd.nudge != nil
	ok := e.runWakePlan(cmd, agent)
	// A remote handoff may have selected a fresh local route. Record the
	// route actually executed, including its refreshed keys and socket write.
	native := !cmd.commandDelivery()
	if ok {
		if cmd.deliverySettled(native, written) {
			e.releaseWake(agent, e.wakeStamp(agent))
			return true // reservation lost or suppressed; no turn was started
		}
		if native {
			e.recordSocketOutcome(*cmd, true)
		} else {
			e.recordCommandWritten(*cmd, started)
		}
		e.noteDibsStartedTurn(agent, *cmd, started)
		e.clearWakeAttempts(agent)
		e.forgetWakeFailures(agent)
		return true
	}
	if native {
		e.recordSocketOutcome(*cmd, false)
	}
	if cmd.commandOutcome.Deferred {
		// No input was submitted. Leave these keys fresh for new mail or
		// reconnect; receipt-only deferral is neither an offer nor a failure.
		e.clearWakeAttempts(agent)
		return false
	}
	if !cmd.retryAllowed() {
		e.recordNonRetryableWake(*cmd)
		return false
	}
	e.reportWakeFailure(agent)
	return false
}

func (e *Engine) refreshWakePlan(ctx context.Context, cmd wakePlan) (string, []string, error) {
	res, err := e.query(ctx, func() core.Result {
		l := e.state.Agents[cmd.agent]
		text := ""
		var keys []string
		if l != nil && !l.Retired() && l.SessionIsCurrent(cmd.session) {
			now := time.Now()
			text = e.freshPlanText(l, cmd, now)
			if text != "" && cmd.commandDelivery() {
				keys = e.freshCommandKeys(l.ID, now)
			}
		}
		if text == "" {
			e.wakers.mu.Lock()
			if timer := e.wakers.deferred[cmd.agent]; timer != nil {
				timer.Stop()
			}
			delete(e.wakers.deferred, cmd.agent)
			delete(e.wakers.failedCauses, cmd.agent)
			e.wakers.mu.Unlock()
		}
		return core.Result{"digest": text, "command_keys": keys}
	})
	if err != nil {
		return "", nil, err
	}
	text, _ := res["digest"].(string)
	keys, _ := res["command_keys"].([]string)
	return text, keys, nil
}

func (e *Engine) freshPlanText(l *core.Agent, cmd wakePlan, now time.Time) string {
	if r := e.codexTurnReport(l); cmd.nudge != nil && r != nil && r.Outcome == core.CodexTurnModelRefusal {
		return "" // a refusal observed after the bounded check still prevents the explicit nudge
	}
	switch {
	case !cmd.commandDelivery():
		if e.socketDaemonReady(l, now) {
			return e.socketDigest(l, now)
		}
	default:
		if len(e.freshCommandKeys(l.ID, now)) > 0 {
			return e.currentWakeDigest(l)
		}
	}
	return ""
}
