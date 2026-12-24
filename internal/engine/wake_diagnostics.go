// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/wakeexec"
)

type wakeDiagnostic struct {
	Route       string    `json:"route"`
	Outcome     string    `json:"outcome"`
	ObservedAt  time.Time `json:"observed_at"`
	created     uint64
	antigravity uint64
	session     string
	thread      string
	attemptedAt time.Time
}

type wakeDiagnosticTarget struct {
	owner, session, thread, binary string
	incarnation, queueEpoch        uint64
	commandEpoch                   string
	antigravity                    uint64
}

// DiagnoseWake reads one binding and, for a configured local app route, its
// read-only app metadata. It leaves coordination timestamps and delivery
// receipts alone.
func (e *Engine) DiagnoseWake(ctx context.Context, token, ref string) (core.Result, error) {
	var target wakeDiagnosticTarget
	res, err := e.query(ctx, func() core.Result {
		actor, refused := e.authObserve(token, time.Now())
		if refused != nil {
			return refused
		}
		if !actor.IsCoordinator() {
			return core.Result{"error": core.ErrNotCoordinator}
		}
		op := &core.Op{Kind: core.OpMergeAgents, To: ref}
		if _, err := e.resolveAgentRefs(op); err != nil {
			return core.Result{"error": err}
		}
		agent := e.state.Agents[op.To]
		if agent == nil || agent.Retired() {
			return core.Result{"error": &core.Error{
				Code: "E_NO_AGENT", Msg: "active binding not found",
				Hint: "call check_in and use the agent's id from the board",
			}}
		}
		target = e.wakeDiagnosticTarget(agent)
		return e.localWakeDiagnostics(agent, target)
	})
	if err != nil || target.binary == "" {
		return res, err
	}
	app := wakeexec.DiagnoseAppThread(ctx, target.binary, target.thread)
	return e.query(ctx, func() core.Result {
		actor := e.state.AgentByToken(token)
		if actor == nil || !actor.IsCoordinator() {
			return core.Result{"error": core.ErrNotCoordinator}
		}
		a := e.state.Agents[target.owner]
		if a == nil || a.Retired() || e.wakeDiagnosticTarget(a) != target {
			return core.Result{"error": &core.Error{
				Code: "E_BINDING_CHANGED", Msg: "agent binding changed during the app observation",
				Hint: "call diagnose_wake again for the agent's current binding",
			}}
		}
		res["app"] = app
		e.decorateLastNudge(res, a)
		e.cacheWakeDiagnosticTurn(target, app)
		if q := e.queueWakeView(a, time.Now()); q != nil {
			res["last_queue_observation"] = q
		}
		return res
	})
}

func (e *Engine) cacheWakeDiagnosticTurn(target wakeDiagnosticTarget, app wakeexec.AppThreadDiagnostics) {
	var startedAt time.Time
	if app.LastTurnStartedAt != nil && app.ThreadSource != "" && app.ThreadSource != wakeexec.QueueThreadExecSource {
		startedAt = *app.LastTurnStartedAt
	}
	e.wakers.mu.Lock()
	defer e.wakers.mu.Unlock()
	e.wakers.noteAppBoardTurnLocked(target.owner, nativeContactFence{
		created: target.incarnation, session: target.session, thread: target.thread,
		queueEpoch: target.queueEpoch, commandEpoch: target.commandEpoch,
	}, app.TurnActivity, startedAt)
}

func (e *Engine) wakeDiagnosticTarget(l *core.Agent) wakeDiagnosticTarget {
	x := wakeDiagnosticTarget{owner: l.ID, incarnation: l.CreatedSerial, session: wakeSessionOf(l), thread: threadIDOf(l)}
	e.wakers.mu.Lock()
	defer e.wakers.mu.Unlock()
	x.queueEpoch, x.commandEpoch = e.wakers.queueEpoch.Load(), e.commandEpoch[l.ID]
	x.antigravity = e.antigravityBinding(l)
	if e.remoteHostOf(l) != "" && antigravityHarness(l) {
		x.antigravity = joinedAntigravityBinding(l)
		x.thread, x.session = l.CurrentSession, l.CurrentSession
		return x // this machine cannot inspect the destination app
	}
	if x.thread == "" || !e.queueWakeEligible(l) {
		return x
	}
	cmd := e.commandFor(l)
	if wakeexec.NativeQueueTemplate(cmd.argv) {
		x.binary = cmd.argv[0]
	} else if wakeexec.NativeQueueTemplate(cmd.fallback) {
		x.binary = cmd.fallback[0]
	}
	return x
}

func (e *Engine) localWakeDiagnostics(l *core.Agent, target wakeDiagnosticTarget) core.Result {
	out := core.Result{
		"agent": l.ID, "harness": wakeHarness(l), "surface": surfaceOf(l),
		"session": target.session, "thread": target.thread, "serial": e.state.Serial,
	}
	e.decorateExitedRegistration(out, l)
	e.decorateLastNudge(out, l)
	if surfaceOf(l) == harnessenv.ChatGPTCloudExec {
		out["thread_source"] = "cloud"
	}
	e.decorateAntigravityDiagnostics(out, l, target.antigravity)
	if q := e.queueWakeView(l, time.Now()); q != nil {
		out["last_queue_observation"] = q
	}
	if e.boundCodexTurnReport(l).Stuck() {
		out["turn"] = "stuck"
	}
	if d, ok := e.currentWakeDiagnostic(target); ok {
		out["last_attempt"] = d
	}
	if wakeHarness(l) == "codex" {
		out["finishing_hook"] = e.codexFinishingHookEvidence(l)
		now := time.Now()
		if work := e.stalledWorkAt(l, e.obligationsOf(l.ID, now), now); len(work.slots) > 0 {
			view := core.Result{
				"request_serials": work.requestSerials(), "declaration_count": len(work.slots) - len(work.requests),
			}
			if hint := e.interruptedQueueWorkHint(l); hint != "" {
				view["hint"] = hint
			}
			out["stalled_work"] = view
		}
	}
	if c := e.antigravityAccepted[l.ID]; !c.nextCheck.IsZero() && c.matches(e, l) {
		out["contact_deferred"] = c.diagnostic()
	}
	e.decorateClaudeWakeDiagnostics(out, l)
	if contact := e.latestContactDiagnostic(l); contact != nil {
		out["contact_escalation"] = contact
	}
	e.decorateVouchedContact(out, l)
	return out
}

func (e *Engine) decorateClaudeWakeDiagnostics(out core.Result, l *core.Agent) {
	if alert, ok := e.closedClaudeBinding(l); ok && alert.appSession != "" {
		out["app_session"] = alert.appSession
	}
	if evidence, ok := e.joinedClaudeEvidence(l); ok && evidence.rebindRefusal != "" {
		out["claude_rebind_refusal"] = evidence.rebindRefusal
	}
	if episode := l.ClaudeRelay; episode != nil {
		addClaudeRelayAssignment(out, episode)
		out["relay_active"] = e.state.ActiveClaudeRelay(l) != nil
	}
}

func (e *Engine) decorateAntigravityDiagnostics(out core.Result, l *core.Agent, binding uint64) {
	if e.localAntigravity(l) {
		out["antigravity_wake_bound"] = binding != 0
		if model := e.antigravityModelView(l, time.Now()); model != nil {
			out["antigravity_wake"] = model
		}
	}
	if e.remoteHostOf(l) != "" && antigravityHarness(l) {
		out["antigravity_wake_bound"] = binding != 0
		out["route_note"] = e.joinedAntigravityWakeNote(l)
	}
}

func (e *Engine) latestContactDiagnostic(l *core.Agent) core.Result {
	var latest *core.ContactEscalation
	for _, c := range e.state.Contacts {
		if c.Recipient == l.ID && c.Serial > l.CreatedSerial && (latest == nil || c.Serial > latest.Serial) {
			latest = c
		}
	}
	if latest == nil {
		return nil
	}
	return core.Result{
		"contact_serial": latest.Serial, "msg_serial": latest.OldestSerial, "state": e.contactPostingState(latest),
		"reason": latest.Reason, "host_agent": latest.HostAgent,
	}
}

func (e *Engine) currentDibsTurn(l *core.Agent) dibsTurnRecord {
	e.wakers.mu.Lock()
	record := e.wakers.dibsTurn[l.ID]
	e.wakers.mu.Unlock()
	if !record.matches(l.CreatedSerial, wakeSessionOf(l), e.remoteHostOf(l)) {
		return dibsTurnRecord{}
	}
	return record
}

// Evidence from this daemon's current binding. A missing observation says
// nothing about whether the harness installed, approved or enabled a hook.
func (e *Engine) codexFinishingHookEvidence(l *core.Agent) core.Result {
	record := e.currentDibsTurn(l)
	result := core.Result{}
	if !record.finishingHookAt.IsZero() {
		result["last_observed_at"] = record.finishingHookAt
	}
	if record.offeredAt.IsZero() {
		result["state"] = "unknown"
		result["reason"] = "No wake offer is on record for the current binding. " +
			"A daemon restart clears this in-memory evidence."
		return result
	}
	result["wake_offered_at"] = record.offeredAt
	result["state"] = "not_observed"
	if !record.finishingHookAt.Before(record.offeredAt) {
		result["state"] = "observed"
	}
	return result
}

func (e *Engine) currentWakeDiagnostic(target wakeDiagnosticTarget) (wakeDiagnostic, bool) {
	e.wakers.mu.Lock()
	defer e.wakers.mu.Unlock()
	d, ok := e.wakers.diagnostics[target.owner]
	return d, ok && d.created == target.incarnation && d.session == target.session &&
		d.thread == target.thread && d.antigravity == target.antigravity
}

func diagnosticWakeResult(plan *wakePlan, success bool) (route, outcome string) {
	outcome = "failed"
	if success {
		outcome = "accepted"
	}
	var disposition string
	if plan.nativeOutcome != nil {
		disposition = plan.nativeOutcome.Disposition
	}
	switch {
	case max(plan.request.AntigravityBinding, plan.antigravity) != 0:
		return antigravityRoute, antigravityDiagnosticOutcome(plan, outcome)
	case plan.host != "":
		if disposition != "" {
			return "host_bridge", disposition
		}
		return "host_bridge", outcome
	case plan.queueOutcome != nil && plan.queueOutcome.ThreadState == "gone":
		return "app_queue", "gone"
	case plan.queueOutcome != nil && plan.queueOutcome.Admission != "":
		return "app_queue", plan.queueOutcome.Admission
	case disposition != "":
		return "native_app", disposition
	case len(plan.argv) > 0:
		return "command", outcome
	case plan.socketWritten != nil && *plan.socketWritten:
		return "session_socket", "written"
	default:
		return "session_socket", "unconfirmed"
	}
}

func antigravityDiagnosticOutcome(plan *wakePlan, outcome string) string {
	if native := plan.nativeOutcome; native != nil {
		if native.Settled {
			return "settled"
		}
		if native.Disposition != "" {
			return native.Disposition
		}
	}
	if plan.commandOutcome.NoRetry && !plan.commandOutcome.OK {
		return "unknown"
	}
	return outcome
}

func (e *Engine) noteWakeDiagnostic(plan *wakePlan, agent string, at time.Time, success bool) {
	route, outcome := diagnosticWakeResult(plan, success)
	e.wakers.mu.Lock()
	stale := len(plan.argv) != 0 && plan.queueEpoch != e.wakers.queueEpoch.Load()
	if stale {
		e.wakers.mu.Unlock()
		return
	}
	e.storeWakeDiagnosticLocked(agent, wakeDiagnostic{
		Route: route, Outcome: outcome, ObservedAt: time.Now().UTC(),
		created: plan.createdSerial, session: plan.session, thread: plan.thread, attemptedAt: at,
		antigravity: max(plan.antigravity, plan.request.AntigravityBinding),
	})
	e.wakers.mu.Unlock()
}

func (e *Engine) storeWakeDiagnostic(agent string, record wakeDiagnostic) {
	e.wakers.mu.Lock()
	defer e.wakers.mu.Unlock()
	e.storeWakeDiagnosticLocked(agent, record)
}

func (e *Engine) storeWakeDiagnosticLocked(agent string, record wakeDiagnostic) {
	if e.wakers.diagnostics[agent].attemptedAt.After(record.attemptedAt) {
		return
	}
	if e.wakers.diagnostics == nil {
		e.wakers.diagnostics = map[string]wakeDiagnostic{}
	}
	if _, tracked := e.wakers.diagnostics[agent]; !tracked && len(e.wakers.diagnostics) >= 4096 {
		oldest := agent
		for id, record := range e.wakers.diagnostics {
			if oldest == agent || record.attemptedAt.Before(e.wakers.diagnostics[oldest].attemptedAt) {
				oldest = id
			}
		}
		delete(e.wakers.diagnostics, oldest)
	}
	e.wakers.diagnostics[agent] = record
}
