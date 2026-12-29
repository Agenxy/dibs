// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"sort"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

type dibsTurnRecord struct {
	at, offeredAt, finishingHookAt time.Time
	created                        uint64
	session, host                  string
}

func (r dibsTurnRecord) matches(created uint64, session, host string) bool {
	return r.created == created && r.session == session && r.host == host
}

// noteDibsStartedTurn records observed delivery. A native steer cannot
// identify who started an already active
// turn. A native start receipt or successful Codex queue command is evidence
// of Dibs offering work, independent of any eventual finishing hook.
func (e *Engine) noteDibsStartedTurn(agent string, plan wakePlan, started time.Time) {
	e.wakers.mu.Lock()
	defer e.wakers.mu.Unlock()
	record := e.wakers.dibsTurn[agent]
	if !record.matches(plan.createdSerial, plan.session, plan.host) {
		record = dibsTurnRecord{created: plan.createdSerial, session: plan.session, host: plan.host}
	}
	record.at = time.Now()
	if plan.nativeOutcome != nil && plan.nativeOutcome.Disposition == "accepted" ||
		plan.queuedDelivery() {
		record.offeredAt = started
	}
	e.wakers.storeDibsTurn(agent, record)
}

func (w *wakers) storeDibsTurn(agent string, record dibsTurnRecord) {
	if w.dibsTurn == nil {
		w.dibsTurn = map[string]dibsTurnRecord{}
	}
	w.dibsTurn[agent] = record
}

func (e *Engine) noteFinishingHook(l *core.Agent, now time.Time) bool {
	if wakeHarness(l) != "codex" {
		return false
	}
	e.wakers.mu.Lock()
	defer e.wakers.mu.Unlock()
	record := e.wakers.dibsTurn[l.ID]
	session, host := wakeSessionOf(l), e.remoteHostOf(l)
	if !record.matches(l.CreatedSerial, session, host) {
		record = dibsTurnRecord{created: l.CreatedSerial, session: session, host: host}
	}
	record.finishingHookAt = now
	e.wakers.storeDibsTurn(l.ID, record)
	return true
}

// notePersonPrompted forgets that: a person is in the conversation now.
func (e *Engine) notePersonPrompted(agent string) {
	e.wakers.mu.Lock()
	defer e.wakers.mu.Unlock()
	delete(e.wakers.dibsTurn, agent)
}

// openOf lists working commitments in slot order.
func openOf(slots []core.Slot) []core.Slot {
	var open []core.Slot
	for _, s := range slots {
		if strings.TrimSpace(s.Waiting) == "" && strings.TrimSpace(s.Text) != "" {
			open = append(open, s)
		}
	}
	sort.Slice(open, func(i, j int) bool { return open[i].ID < open[j].ID })
	return open
}

// notePromptFrom clears Dibs delivery attribution when a person prompts.
func (e *Engine) notePromptFrom(agent, event string) {
	if event == "UserPromptSubmit" {
		e.notePersonPrompted(agent)
	}
}
