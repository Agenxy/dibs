// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"log/slog"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/wakeexec"
)

func (e *Engine) prepareRemoteWake(plan wakePlan, agent string) core.Result {
	var pending pendingWake
	var id uint64
	if e.wakeContext != nil && !e.refreshRemoteNavigationLocked(&plan, agent) {
		return core.Result{"plan": plan}
	}
	if plan.host != "" {
		pending, id = e.enqueueRemoteWake(&plan, agent)
		if id == 0 && plan.routeRefreshed {
			e.refuseChangedRouteLocked(&plan, e.state.Agents[agent])
		}
	}
	return core.Result{"ready": true, "plan": plan, "pending": pending, "id": id}
}

// The writer checks the binding and enqueues the nonblocking bridge request
// in one turn. An update cannot slip between a successful check and handoff.
// No command, app probe or wait runs here.
func (e *Engine) refreshRemoteNavigationLocked(plan *wakePlan, agent string) bool {
	l := e.state.Agents[agent]
	if plan.trackOffer && e.noCurrentWakeWork(l) {
		settleWakePlan(plan)
		return false // handled mail must not manufacture a missing-route alert
	}
	if !e.remotePlanCurrent(l, *plan) && !e.rebuildWakeRouteLocked(plan, l) {
		return false
	}
	if plan.trackOffer && !e.refreshCurrentRouteMail(l, plan) {
		return false
	}
	if plan.host != "" {
		plan.request.NoNavigation = plan.request.AntigravityBinding != 0 || archivedApp(l)
		if archivedApp(l) {
			e.noteAppBinding(l, "archived")
		}
		return e.gateJoinedCodexContact(plan, l)
	}
	return true
}

func (e *Engine) noCurrentWakeWork(l *core.Agent) bool {
	return l != nil && !l.Retired() && len(e.deliveryKeysAt(l.ID, time.Now())) == 0
}

func (e *Engine) remotePlanCurrent(l *core.Agent, plan wakePlan) bool {
	if l == nil || l.Retired() || l.CreatedSerial != plan.createdSerial ||
		e.remoteHostOf(l) != plan.host || surfaceOf(l) != plan.request.Surface ||
		wakeHarness(l) != plan.request.Harness || cwdOf(l) != plan.cwd || !l.SessionIsCurrent(plan.session) {
		return false
	}
	binding := joinedAntigravityBinding(l)
	if binding != plan.request.AntigravityBinding {
		return false
	}
	if binding != 0 {
		return l.CurrentSession == plan.thread
	}
	return threadIDOf(l) == plan.thread
}

func (e *Engine) rebuildWakeRouteLocked(plan *wakePlan, l *core.Agent) bool {
	if l == nil || l.Retired() || plan.routeRefreshed {
		e.refuseChangedRouteLocked(plan, l)
		return false
	}
	kind, from := e.oldestBlocking(l.ID)
	e.wakers.mu.Lock()
	cool, configured, ok := e.wakeRoute(l)
	var fresh wakePlan
	if ok {
		fresh, ok = e.buildWakePlan(l, kind, core.Event{Agent: from}, cool, configured, time.Now())
	}
	e.wakers.mu.Unlock()
	if !ok {
		e.refuseChangedRouteLocked(plan, l)
		return false
	}
	fresh.routeRefreshed = true
	fresh.trackOffer, fresh.socketWritten = plan.trackOffer, plan.socketWritten
	fresh.mailArrival = plan.mailArrival
	// Preserve the outcome observed by value-taking decision callers too.
	if plan.nativeOutcome != nil {
		fresh.nativeOutcome = plan.nativeOutcome
	}
	*plan = fresh
	return true
}

func (e *Engine) refreshCurrentRouteMail(l *core.Agent, plan *wakePlan) bool {
	now := time.Now()
	text := e.freshPlanText(l, *plan, now)
	if text == "" {
		settleWakePlan(plan)
		return false // the mail was already handled; no turn was started
	}
	if plan.commandDelivery() {
		plan.commandKeys = e.freshCommandKeys(l.ID, now)
	} else {
		plan.notice = text // private digest never enters command argv
	}
	return true
}

func settleWakePlan(plan *wakePlan) {
	if plan.nativeOutcome == nil {
		plan.nativeOutcome = new(wakeexec.NativeOutcome)
	}
	plan.nativeOutcome.Settled = true
}

func (e *Engine) refuseChangedRouteLocked(plan *wakePlan, l *core.Agent) {
	if plan.nativeOutcome == nil {
		plan.nativeOutcome = new(wakeexec.NativeOutcome)
	}
	plan.nativeOutcome.NoRetry = true
	plan.routeRefused = true
	reason := "route_changed"
	if archivedApp(l) {
		reason = "archived"
	}
	e.noteAppBinding(l, reason)
}

// Caller holds the writer (except decision-only fixtures). The host mutex
// also protects a bridge channel from concurrent replacement/close.
//
// A host that cannot take a no-navigation plan is a KNOWN refusal before any
// handoff, the same as refuseChangedRouteLocked, so it marks routeRefused on
// the caller's plan. It once set NoRetry on a copy and left routeRefused
// unset, and an archived-thread wake that reached this branch rather than
// the route refresh was then reported to its senders as an unknown native
// reply. Which branch an archived wake reached depended on timing, so the
// production-wake test failed only under load.
func (e *Engine) enqueueRemoteWake(plan *wakePlan, agent string) (pendingWake, uint64) {
	hw := &e.hostWakes
	hw.mu.Lock()
	defer hw.mu.Unlock()
	b := hw.bridges[plan.host]
	if !b.canWake(plan.request.Harness, plan.request.AntigravityBinding) {
		slog.Info("no wake: the agent's host has no bridge attached", "agent", agent, "host", plan.host)
		return pendingWake{}, 0
	}
	e.restrictOldAppBridge(plan, b, agent)
	if !hostCanReceivePlan(*plan, b) {
		if plan.nativeOutcome == nil {
			plan.nativeOutcome = new(wakeexec.NativeOutcome)
		}
		plan.nativeOutcome.NoRetry = true
		plan.routeRefused = true
		if e.wakeContext != nil && archivedApp(e.state.Agents[agent]) {
			e.noteAppBinding(e.state.Agents[agent], "archived")
		}
		return pendingWake{}, 0
	}
	if len(b.ch) >= wakeRequestBuffer {
		slog.Info("no wake: the host's bridge is not reading its requests", "agent", agent, "host", plan.host)
		return pendingWake{}, 0 // keep the additional native check slot free
	}
	plan.request.TrackQueueOpen = b.codexQueueOpen && plan.request.Surface == harnessenv.ChatGPTApp &&
		!plan.request.NoNavigation
	req := plan.request
	req.ID = hw.nextRequestIDLocked()
	pending := pendingWake{
		host: plan.host, bridge: b, ch: make(chan WakeResult, 1), plan: *plan, sentAt: time.Now(),
		native: req.AntigravityBinding != 0 || b.nativeApp && req.Surface == harnessenv.ChatGPTApp,
	}
	if hw.pending == nil {
		hw.pending = map[uint64]pendingWake{}
	}
	hw.pending[req.ID] = pending
	select {
	case b.ch <- req:
		if pending.native && plan.nativeOutcome != nil {
			*plan.nativeOutcome = wakeexec.NativeOutcome{NoRetry: true, Disposition: "unknown"}
		}
		return pending, req.ID
	default:
		delete(hw.pending, req.ID)
		slog.Info("no wake: the host's bridge is not reading its requests", "agent", agent, "host", plan.host)
		return pendingWake{}, 0
	}
}

// A dormant older bridge may still navigate on a cold route. Restrict it
// to its explicitly negotiated native-only contract; absence of the new
// capability cannot authorize app activation. Called on the writer with
// the host-bridge lock held, before admitting any request.
func (e *Engine) restrictOldAppBridge(plan *wakePlan, bridge *hostBridge, agent string) {
	if bridge.backgroundOnly || !remoteAppWake(plan.request) {
		return
	}
	plan.request.NoNavigation = true
	if e.wakeContext != nil && !archivedApp(e.state.Agents[agent]) {
		e.noteAppBinding(e.state.Agents[agent], "waiting-thread-open")
	}
}
