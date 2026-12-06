// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

// The first coordinator check-in or a committed lifecycle event can observe
// stale work. A silent board acquires no new wake timer. Public board renders
// are reads, and the system notice records an observation, never a turn end.
func (e *Engine) observeStalledWork(now time.Time, observer, onlyWorker string) {
	now = now.Round(0)
	if onlyWorker != "" {
		e.observeStalledWorker(e.state.Agents[onlyWorker], observer, now)
		return
	}
	for _, id := range sortedAgentIDs(e.state) {
		if id != observer {
			e.observeStalledWorker(e.state.Agents[id], observer, now)
		}
	}
}

func (e *Engine) observeStalledWorker(worker *core.Agent, observer string, now time.Time) {
	work, fresh := e.stalledWorkCandidate(worker, now)
	if len(work.slots) == 0 {
		return
	}
	coordinator := e.stalledWorkCoordinator(worker.ID, observer)
	if coordinator != "" && e.reportStalledWork(worker, work, coordinator, now) {
		return
	}
	// Holding an observation does not mark it sent. A coordinator arrival
	// or a later check-in can deliver the same episode, even after replay.
	if fresh && (worker.StalledWorkNotice == nil || worker.StalledWorkNotice.DeclarationSerial < work.version) {
		e.holdStalledWork(worker, work.version, now)
	}
}

func (e *Engine) stalledWorkCandidate(worker *core.Agent, now time.Time) (stalledWork, bool) {
	if worker == nil || worker.Retired() || wakeHarness(worker) != "codex" {
		return stalledWork{}, false
	}
	e.wakers.mu.Lock()
	wake, turn := e.wakers.dibsTurn[worker.ID], e.boardTurnOf(worker)
	e.wakers.mu.Unlock()
	prior := worker.StalledWorkNotice
	hint := e.interruptedQueueWorkHint(worker)
	fresh := hint != "" || e.missingFinishForStalledWork(worker, wake, now)
	pending := e.pendingStalledWork(worker, wake, prior, now)
	if !fresh && !pending {
		return stalledWork{}, false
	}
	work := e.stalledWorkAt(worker, e.obligationsOf(worker.ID, now), now)
	work.hint = hint
	if prior != nil && !stalledWorkVersionEligible(prior, work.version, pending, fresh) {
		return stalledWork{}, false
	}
	if len(work.slots) == 0 {
		return stalledWork{}, false
	}
	if e.queueWakeEligible(worker) {
		rollout := harnessenv.RecentCodexRolloutActivity(threadIDOf(worker), now, workingWithin)
		if rollout.ObservedAt.After(turn.ObservedAt) {
			turn = rollout
		}
	}
	if turn.State == harnessenv.TurnInProgress && now.Sub(turn.ObservedAt) <= workingWithin {
		return stalledWork{}, false
	}
	return work, fresh
}

func stalledWorkVersionEligible(prior *core.StalledWorkNotice, version uint64, pending, fresh bool) bool {
	if version == prior.DeclarationSerial {
		return pending
	}
	return fresh && version > prior.DeclarationSerial
}

func (e *Engine) pendingStalledWork(
	worker *core.Agent, wake dibsTurnRecord, prior *core.StalledWorkNotice, now time.Time,
) bool {
	if prior == nil || prior.NoticeSerial != 0 ||
		prior.Session != wakeSessionOf(worker) || prior.Host != e.remoteHostOf(worker) ||
		wake.offeredAt.After(prior.ObservedAt) {
		return false
	}
	seen, _ := e.evidenceWithSource(worker, false) // startup grace is not work
	return !seen.After(prior.ObservedAt) && now.Sub(seen) > workingWithin &&
		wake.finishingHookAt.Before(prior.ObservedAt)
}

func (e *Engine) stalledWorkCoordinator(worker, observer string) string {
	human, reporter := e.humanRowLocked(), e.dibsRowLocked()
	if observer != worker && observer != human && observer != reporter {
		if row := e.state.Agents[observer]; row != nil && row.IsCoordinator() {
			return observer
		}
	}
	live, dormant := e.coordinatorsByLiveness(worker, human, reporter)
	if live != "" {
		return live
	}
	return dormant
}

func (e *Engine) missingFinishForStalledWork(worker *core.Agent, wake dibsTurnRecord, now time.Time) bool {
	if wake.session == "" || !wake.matches(worker.CreatedSerial, wakeSessionOf(worker), e.remoteHostOf(worker)) ||
		wake.offeredAt.IsZero() || now.Sub(wake.offeredAt) < workingWithin ||
		now.Sub(e.lastEvidenceOf(worker)) <= workingWithin || !wake.finishingHookAt.Before(wake.offeredAt) {
		return false
	}
	e.wakers.mu.Lock()
	defer e.wakers.mu.Unlock()
	return e.wakers.dibsTurn[worker.ID] == wake
}

type stalledWork struct {
	version  uint64
	slots    []core.Slot
	requests map[uint64]int64 // request serial to seconds since recipient activity
	oldest   time.Time
	hint     string
}

func (w stalledWork) requestSerials() []uint64 {
	return slices.Sorted(maps.Keys(w.requests))
}

func (e *Engine) stalledWorkAt(worker *core.Agent, obligations []*core.Message, now time.Time) stalledWork {
	var work stalledWork
	for _, slot := range openOf(workSlots(worker, obligations, false)) {
		work.version = max(work.version, slot.UpdatedSerial)
		if at, request := e.workSlotAgeSource(worker, slot); !at.IsZero() && now.Sub(at) >= workingWithin {
			work.slots = append(work.slots, slot)
			if request != 0 {
				if work.requests == nil {
					work.requests = make(map[uint64]int64)
				}
				work.requests[request] = declarationAge(at, now)
			}
			if work.oldest.IsZero() || at.Before(work.oldest) {
				work.oldest = at
			}
		}
	}
	return work
}

func (e *Engine) holdStalledWork(worker *core.Agent, version uint64, now time.Time) {
	op := &core.Op{
		Kind: core.OpStalledWorkObserved, StalledWorker: worker.ID,
		SessionID: wakeSessionOf(worker), StalledWorkerHost: e.remoteHostOf(worker), DeclarationSerial: version,
	}
	if err := e.state.Admit(op); err == nil {
		_, _ = e.applyAndLedger(op, now)
	}
}

func (e *Engine) reportStalledWork(worker *core.Agent, work stalledWork, coordinator string, now time.Time) bool {
	reporter := e.state.Agents[e.dibsRowLocked()]
	if reporter == nil || reporter.Token == "" || reporter.Status != core.StatusActive {
		res, err := e.exec(dibsRegistration(), now)
		_, token, err := dibsRegistrationResult(res, err)
		if err != nil {
			slog.Warn("could not prepare the stalled work notice", "agent", worker.ID, "err", err)
			return false
		}
		reporter = e.state.AgentByToken(token)
	}

	op := &core.Op{
		Kind: core.OpStalledWorkNotified, AgentID: reporter.ID, Token: reporter.Token,
		To: coordinator, MsgType: core.MsgNotify, Body: stalledWorkBody(worker, work, now, e.state.Limits.MaxBodyBytes),
		StalledWorker: worker.ID, SessionID: wakeSessionOf(worker), StalledWorkerHost: e.remoteHostOf(worker),
		DeclarationSerial: work.version, MailboxCapacity: true, MailboxUnreadOnly: true,
	}
	err := e.state.Admit(op)
	if err == nil {
		_, err = e.applyAndLedger(op, now)
	}
	if err != nil {
		slog.Warn("could not send the stalled work notice", "agent", worker.ID, "coordinator", coordinator, "err", err)
	}
	return err == nil
}

func stalledWorkBody(worker *core.Agent, work stalledWork, now time.Time, limit int) string {
	var body strings.Builder
	fmt.Fprintf(&body, "Declared work for %q is stalled. ", worker.Name)
	if work.hint != "" {
		body.WriteString(work.hint)
	} else {
		body.WriteString("No finishing hook was observed for this session.")
	}
	for _, slot := range work.slots[:min(3, len(work.slots))] {
		text := trimRunes(squashSpace(slot.Text, 180), 180)
		fmt.Fprintf(&body, "\n%s: %q", slot.ID, text)
	}
	fmt.Fprintf(&body, "\n%d stalled items (%d requests, %d declarations).",
		len(work.slots), len(work.requests), len(work.slots)-len(work.requests))
	body.WriteString(" Owed work also includes recent, queued and parked requests.")
	fmt.Fprintf(&body, "\nThe oldest stalled item is unchanged for %s.", now.Sub(work.oldest).Truncate(time.Minute))
	if work.hint != "" {
		fmt.Fprintf(&body, "\nCall diagnose_wake(agent:%q) for the queue observation and current stalled work.", worker.ID)
	} else {
		fmt.Fprintf(&body, "\nCall diagnose_wake(agent:%q) for finishing_hook and the current stalled_work.request_serials.",
			worker.ID)
		body.WriteString(" On the agent's machine, a coordinator can check saved approval with " +
			"`DIBS_ADMIN=1 dibs codex-hooks --json`. If the hooks are untrusted on disk, " +
			"run `DIBS_ADMIN=1 dibs codex-hooks --trust` there. If disk trust is fine and " +
			"finishing_hook is not_observed, the loaded ChatGPT thread can keep stale hooks until the app reloads them.")
	}
	body.WriteString(" The agent clears the stalled item by reporting progress or completion, or by parking it.")
	requests := work.requestSerials()
	line := stalledRequestLine(requests, limit-body.Len())
	if len(requests) > 0 {
		hint := fmt.Sprintf(" To park request #%d, the worker can call `%s`.", requests[0], parkRequestCall(requests[0]))
		if body.Len()+len(line)+len(hint) <= limit {
			body.WriteString(hint)
		}
	}
	return body.String() + line
}

func stalledRequestLine(requests []uint64, room int) string {
	if len(requests) == 0 {
		return ""
	}
	var line strings.Builder
	fmt.Fprintf(&line, "\nStalled request serials (%d): ", len(requests))
	for i, serial := range requests {
		if i > 0 {
			line.WriteString(", ")
		}
		fmt.Fprint(&line, serial)
		if line.Len()+1 > room {
			const omission = "\nThe serial list exceeds the mail body limit."
			if len(omission) <= room {
				return omission
			}
			return ""
		}
	}
	line.WriteByte('\n')
	return line.String()
}

func (e *Engine) observeStalledWorkEvents(events []core.Event, now time.Time) {
	for _, event := range events {
		switch event.Type {
		case "agent.dormant", "agent.stale":
			e.observeStalledWork(now, "", event.Agent)
		case "agent.role_changed":
			if coordinator := e.state.Agents[event.Agent]; coordinator != nil && coordinator.IsCoordinator() {
				e.observeStalledWork(now, event.Agent, "")
			}
		}
	}
}
