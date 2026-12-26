// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"maps"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/wakeexec"
)

func (b *hostBridge) tracksQueueOpen(request WakeRequest) bool {
	return b.codexQueueOpen && request.Surface == harnessenv.ChatGPTApp && !request.NoNavigation
}

type joinedQueueOpen struct {
	plan  wakePlan
	until time.Time
}

// Each open belongs to the bridge that admitted the command and expires on
// the hub's clock. No open result can change an already acknowledged wake.
const joinedQueueOpenTTL = time.Minute

func (b *hostBridge) rememberQueueOpen(id uint64, plan wakePlan, issued, now time.Time) wakePlan {
	maps.DeleteFunc(b.queueOpens, func(_ uint64, pending joinedQueueOpen) bool { return !now.Before(pending.until) })
	if _, exists := b.queueOpens[id]; exists {
		return wakePlan{}
	}
	plan.queueOutcome = &wakeexec.QueueObservation{IssuedAt: issued, At: now}
	if len(b.queueOpens) >= wakeRequestBuffer {
		return plan // no new open-result lease, but the retained input still needs a check
	}
	if b.queueOpens == nil {
		b.queueOpens = make(map[uint64]joinedQueueOpen)
	}
	b.queueOpens[id] = joinedQueueOpen{plan, now.Add(joinedQueueOpenTTL)}
	return plan
}

func (e *Engine) joinedQueueOpen(host string, id uint64, now time.Time, consume bool) (wakePlan, bool) {
	e.hostWakes.mu.Lock()
	defer e.hostWakes.mu.Unlock()
	b := e.hostWakes.bridges[host]
	if b == nil {
		return wakePlan{}, false
	}
	pending, ok := b.queueOpens[id]
	if consume {
		delete(b.queueOpens, id)
	}
	return pending.plan, ok && now.Before(pending.until)
}

func (e *Engine) completeJoinedQueueOpen(wake WakeResult, now time.Time) bool {
	if wake.QueueOpenResult != "finished" && wake.QueueOpenResult != "failed" {
		return false
	}
	plan, current := e.joinedQueueOpen(wake.Host, wake.ID, now, true)
	if current && wake.QueueOpenResult == "failed" {
		e.noteQueuedOpen(plan, plan.agent, true, now)
	}
	return current
}

func (e *Engine) joinedQueueOpenOwed(p core.HostPrincipal, host string, id uint64) (bool, bool) {
	if p.HostID != host {
		return false, false
	}
	now := time.Now()
	plan, current := e.joinedQueueOpen(host, id, now, false)
	if !current {
		return false, false
	}
	return true, e.queuedOpenCurrent(plan, e.state.Agents[plan.agent]) &&
		e.failedCauseOutstanding(plan.agent, plan.commandKeys)
}
