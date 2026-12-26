// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"log/slog"
	"slices"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

// Only two distinct accepted turns per agent are retained. An actual
// authenticated model call clears the evidence, as does a new wake binding.
type nativeTurnWatch struct {
	host            string
	fence           nativeContactFence
	turns           [2]harnessenv.CodexTurnReceipt
	lastTurnAt      time.Time // hub receipt time
	checkAt         time.Time
	checked         bool
	reason          core.ContactReason
	heldAt          uint64 // only messages written after this hold may probe it
	probe           harnessenv.CodexTurnReceipt
	probeAt         time.Time          // hub receipt time
	contact         uint64             // replayable diagnosed episode; transient binding stays in fence
	alerted         bool               // an ordinary FYI can establish a hold without an alert
	contactDeferred core.ContactReason // a fresh running turn postponed a human alert
	contactCheckAt  time.Time
}

func (e *Engine) noteNativeTurn(p wakePlan, id string, offeredAt, started, now time.Time) {
	l := e.state.Agents[p.agent]
	fence := p.nativeContactFence()
	if id == "" || offeredAt.IsZero() || !e.acceptedContactBinding(fence, l, p.host) {
		return
	}
	if contact := e.contact[p.agent]; contact.created == l.CreatedSerial && !contact.at.Before(started) {
		return
	}
	w, exists := e.nativeTurnWatches[p.agent]
	if !exists || w.host != p.host || !e.acceptedContactBinding(w.fence, l, w.host) ||
		now.Sub(w.lastTurnAt) > acceptedContactAfter {
		w = nativeTurnWatch{host: p.host, fence: fence}
	}
	if id == w.turns[0].ID || id == w.turns[1].ID {
		return // steering can return the same running turn
	}
	w.turns[0], w.turns[1] = w.turns[1], harnessenv.CodexTurnReceipt{ID: id, OfferedAt: offeredAt}
	w.lastTurnAt = now
	w.checkAt, w.checked = now.Add(2*time.Second), false
	if e.nativeTurnWatches == nil {
		e.nativeTurnWatches = map[string]nativeTurnWatch{}
	}
	e.nativeTurnWatches[p.agent] = w
}

// This is before a further native submission. It also covers a new message
// that arrives just ahead of the sweep, without waiting for that sweep.
// The second result identifies the hold episode when this offer is a probe.
func (e *Engine) nativeTurnOffer(p wakePlan) (held bool, probe uint64) {
	var snapshot nativeTurnWatch
	_, err := e.query(e.wakeContext, func() core.Result {
		l := e.state.Agents[p.agent]
		w, ok := e.nativeTurnWatches[p.agent]
		if !ok || w.fence != p.nativeContactFence() || !e.acceptedContactMatches(w.fence, l) {
			return nil
		}
		if w.reason != "" {
			e.joinNativeEpisode(l, w, time.Now())
		}
		snapshot = w
		return nil
	})
	if err != nil {
		return false, 0
	}
	if snapshot.reason == "" {
		return snapshot.turns[0].ID != "" && e.observeNativeTurnFailures(p.agent, snapshot), 0
	}
	if e.observeNativeProbe(p.agent, snapshot) {
		return false, 0
	}
	if p.mailArrival <= snapshot.heldAt || !slices.Contains(p.commandKeys, p.nativeProbeKey()) {
		return true, 0
	}
	return false, snapshot.heldAt
}

func (p wakePlan) nativeProbeKey() string {
	return "mail:" + noticeKey(p.agent, p.mailArrival)
}

// Probe receipts are reconciled on the next delivery decision. No timer
// starts a probe or waits for its outcome. A later receipt supersedes an
// older one, even if its input callback finished first.
func (e *Engine) noteNativeProbe(p wakePlan, heldAt uint64, id string, offeredAt time.Time) {
	w, ok := e.nativeTurnWatches[p.agent]
	if !ok || w.heldAt != heldAt || w.fence != p.nativeContactFence() ||
		w.host != p.host || !e.acceptedContactBinding(w.fence, e.state.Agents[p.agent], w.host) ||
		id == "" || id == w.probe.ID || !offeredAt.After(w.probe.OfferedAt) {
		return
	}
	w.probe = harnessenv.CodexTurnReceipt{ID: id, OfferedAt: offeredAt}
	w.probeAt = time.Now()
	w.checkAt, w.checked = w.probeAt.Add(2*time.Second), false
	e.nativeTurnWatches[p.agent] = w
}

func (e *Engine) observeNativeProbe(agent string, w nativeTurnWatch) bool {
	if w.probe.ID == "" {
		return false
	}
	results, available := e.observeNativeReceipts(agent, w, [2]harnessenv.CodexTurnReceipt{w.probe})
	if !available {
		e.rearmNativeObservation(agent, w)
		return false
	}
	out := results[0]
	if out.Failure == "" && !out.Normal {
		return false
	}
	r, err := e.query(e.wakeContext, func() core.Result {
		current, ok := e.nativeTurnWatches[agent]
		l := e.state.Agents[agent]
		if !ok || current.heldAt != w.heldAt || current.fence != w.fence || current.probe != w.probe ||
			!e.acceptedContactBinding(w.fence, l, w.host) {
			return nil
		}
		if out.Normal {
			delete(e.nativeTurnWatches, agent)
			slog.Debug("native app recovery probe progressed", "agent", agent)
			return core.Result{"recovered": true}
		}
		if !current.alerted {
			e.considerHeldTurnContact(l, &current, out.Failure, time.Now())
		}
		current.probe.ID = "" // retain offer time as the stale-receipt fence
		e.nativeTurnWatches[agent] = current
		slog.Debug("native app recovery probe failed early", "agent", agent, "reason", out.Failure)
		return nil
	})
	return err == nil && r["recovered"] == true
}

// The existing sweep takes at most one quiet-thread observation per pair.
// Normal turns check in and discard the pair before any filesystem read.
func (e *Engine) reconsiderNativeTurns(now time.Time) {
	var ready []string
	for agent, w := range e.nativeTurnWatches {
		l := e.state.Agents[agent]
		if !e.acceptedContactBinding(w.fence, l, w.host) ||
			(w.reason == "" && now.Sub(w.lastTurnAt) > acceptedContactAfter) {
			delete(e.nativeTurnWatches, agent)
			continue
		}
		if w.contactDeferred != "" {
			e.recheckHeldTurnContact(l, &w, now)
			e.nativeTurnWatches[agent] = w
		}
		if w.checkDue(now) {
			ready = append(ready, agent)
		}
	}
	slices.Sort(ready)
	for _, agent := range ready {
		w := e.nativeTurnWatches[agent]
		w.checked = true
		e.nativeTurnWatches[agent] = w
		if w.probe.ID != "" && w.host != "" {
			go e.observeNativeProbe(agent, w)
		} else {
			go e.observeNativeTurnFailures(agent, w)
		}
	}
}

func (w nativeTurnWatch) checkDue(now time.Time) bool {
	pairReady := w.reason == "" && w.turns[0].ID != ""
	probeReady := w.host != "" && w.probe.ID != "" && now.Sub(w.probeAt) < acceptedContactAfter
	return (pairReady || probeReady) && !w.checked && !now.Before(w.checkAt)
}

func (e *Engine) observeNativeTurnFailures(agent string, w nativeTurnWatch) bool {
	if e.wakeContext.Err() != nil {
		return false
	}
	turns, available := e.observeNativeReceipts(agent, w, w.turns)
	if !available {
		e.rearmNativeObservation(agent, w)
		return false
	}
	if turns[0].Failure == "" || turns[1].Failure == "" {
		return false
	}
	reason := turns[1].Failure
	if turns[0].Failure != reason {
		reason = core.ContactTurnsEnded
	}
	r, err := e.query(e.wakeContext, func() core.Result {
		l := e.state.Agents[agent]
		current, ok := e.nativeTurnWatches[agent]
		if !ok || current.turns != w.turns || current.fence != w.fence ||
			!e.acceptedContactBinding(w.fence, l, w.host) {
			return nil
		}
		if current.reason == "" {
			current.reason, current.heldAt = reason, e.state.Serial
			delete(e.acceptedContacts, agent)
			slog.Warn("native app turns ended before Dibs contact; automatic retries held",
				"agent", agent, "reason", reason, "hint", contactReasonText(reason))
			e.considerHeldTurnContact(l, &current, reason, time.Now())
			e.nativeTurnWatches[agent] = current
		}
		return core.Result{"held": true}
	})
	return err == nil && r["held"] == true
}

func (e *Engine) considerHeldTurnContact(l *core.Agent, w *nativeTurnWatch, reason core.ContactReason, now time.Time) {
	if w.host != "" && e.joinedContactBridge(w.host) != nil {
		w.contactDeferred = reason
		e.checkJoinedHeldContact(l.ID, w, now)
		return
	}
	e.evaluateHeldTurnContact(l, w, reason, now)
}

func (e *Engine) recheckHeldTurnContact(l *core.Agent, w *nativeTurnWatch, now time.Time) {
	if w.host != "" {
		e.considerHeldTurnContact(l, w, w.contactDeferred, now)
	} else if !e.recentWakeTurn(e.runningSenderWakeTurn(l, now), now) {
		e.evaluateHeldTurnContact(l, w, w.contactDeferred, now)
	}
}

func (e *Engine) evaluateHeldTurnContact(l *core.Agent, w *nativeTurnWatch, reason core.ContactReason, now time.Time) {
	active := e.runningSenderWakeTurn(l, now)
	// The diagnosed receipts have known outcomes. A watcher can still hold
	// the start of one of them if its finish row arrived just after a read.
	if e.recentWakeTurn(active, now) && active.ID != w.turns[0].ID &&
		active.ID != w.turns[1].ID && active.ID != w.probe.ID {
		for _, m := range e.state.Inbox(l.ID) {
			if m.State == core.MsgStatePending && !m.Consumed && m.ContactEligible() && m.ContactEscalatedAt == 0 {
				e.deferAppContactForTurn(l, m, active, now)
				w.contactDeferred = reason
			}
		}
		return
	}
	e.finishHeldTurnContact(l, w, reason, now)
}

func (e *Engine) finishHeldTurnContact(l *core.Agent, w *nativeTurnWatch, reason core.ContactReason, now time.Time) {
	w.contactDeferred = ""
	w.alerted = e.escalateNativeTurnMail(l, reason, now)
	w.contact = e.nativeEpisode(l)
}

func (e *Engine) escalateNativeTurnMail(l *core.Agent, reason core.ContactReason, now time.Time) bool {
	alerted := false
	episode := e.nativeEpisode(l)
	for _, m := range e.state.Inbox(l.ID) {
		if m.State != core.MsgStatePending || m.Consumed || !m.ContactEligible() {
			continue
		}
		if m.ContactEscalatedAt != 0 {
			alerted = true
			continue
		}
		// The diagnosis kind makes earlier ledger readers refuse before
		// silently dropping the diagnosis. The actor is for their error path.
		op := &core.Op{Kind: core.OpContactDiagnosed, MsgSerial: m.Serial, ContactReason: reason, AgentID: l.ID}
		if episode != 0 {
			op.Kind, op.ContactSerial = core.OpContactJoin, episode
		}
		if err := e.state.Admit(op); err != nil {
			continue
		}
		if _, err := e.applyAndLedger(op, now); err != nil {
			slog.Error("could not record native turn contact", "agent", l.ID, "msg", m.Serial, "err", err)
		} else {
			alerted = true
			episode = e.nativeEpisode(l)
			if e.notifyAppOpenSender(l, m, "", now) {
				e.wakeAppContactSender(m, now)
			}
		}
	}
	return alerted
}

func contactFailureHint(c *core.ContactEscalation) string {
	hint := contactReasonText(c.Reason)
	if c.Quota != nil && !c.Quota.ResetAt.IsZero() {
		hint += " The reported quota reset is at " + wakeTime(c.Quota.ResetAt) + "."
	}
	return hint
}

func contactReasonText(reason core.ContactReason) string {
	const remedy = " Compact the original thread and have it check Dibs, or move the agent to a new thread."
	switch reason {
	case core.ContactContextFull:
		return "The thread's context is full and ChatGPT cannot compact it. Its turns end before reading mail." + remedy
	case core.ContactCompactionFailed:
		return "ChatGPT reports a compaction failure and its turns end before reading mail." + remedy
	case core.ContactTurnsEnded:
		return "ChatGPT turns end immediately without reading mail. " +
			"Open the original thread to inspect the failure or move the agent."
	case core.ContactQueueStateUnknown:
		return "Dibs could not confirm the thread's state or whether its queued notice was delivered."
	case core.ContactQueueInterrupted:
		return interruptedQueueHint
	case core.ContactClaudeUnavailable:
		return "The original Claude Desktop session has no available background input route."
	case core.ContactAntigravityApproval:
		return "This conversation is waiting for your approval of a command in Antigravity."
	case core.ContactAntigravityQuota:
		return "Antigravity reports that the model quota is exhausted."
	case core.ContactAntigravityUnavailable:
		return "Antigravity's model was unavailable after its retries."
	case core.ContactMailboxEpisode:
		return "The recipient can read mail to free capacity."
	case core.ContactHeadlessHosted:
		return "The recipient runs headlessly and its mail waits for its next run."
	case core.ContactVouchedParentHosted:
		return "The recipient's mail waits for its parent to resume it."
	}
	return ""
}

func (e *Engine) observeNativeReceipts(
	agent string, w nativeTurnWatch, turns [2]harnessenv.CodexTurnReceipt,
) ([2]harnessenv.CodexTurnObservation, bool) {
	if w.host != "" {
		return e.observeJoinedCodex(agent, w, turns)
	}
	return harnessenv.ObserveCodexTurns(w.fence.thread, turns), true
}

func (e *Engine) rearmNativeObservation(agent string, watched nativeTurnWatch) {
	_, _ = e.query(e.deliveryContext(), func() core.Result {
		w, ok := e.nativeTurnWatches[agent]
		if ok && w == watched {
			w.checkAt, w.checked = time.Now().Add(20*time.Second), false
			e.nativeTurnWatches[agent] = w
		}
		return nil
	})
}
