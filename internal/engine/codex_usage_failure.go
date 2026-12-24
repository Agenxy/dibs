// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

// A usage failure can end a genuinely accepted input without any Stop. Only
// the receipt's exact attributed turn may release that input's unread mail.
func (e *Engine) usageFailureObserved(l *core.Agent, watch *senderWakeWatch, now time.Time) {
	if !e.currentUsageCause(l, e.codexTurnCauses[l.ID]) || e.usageNewerRunningTurn(l, watch.turn, now) {
		return
	}
	r := e.codexTurnReport(l)
	var u *codexUsageWake
	reheld := false
	for id, receipt := range watch.items {
		failure := receipt.failure
		m := e.state.Messages[id]
		if !e.usageFailureCovers(l, r, m, failure) {
			continue
		}
		u = e.ensureUsageWake(l)
		if u.fence != watch.fence {
			return
		}
		e.captureUsageMail(l, u)
		delete(e.commandWritten, "mail:"+noticeKey(l.ID, id))
		// The next actual offer must get its own turn id and attribution. An
		// old failed receipt otherwise keeps describing the first attempt.
		delete(watch.items, id)
		next := now.Add(usageProbeDelay(u.attempts))
		if u.after.Before(next) {
			u.after = next
		}
		if u.episode.IsZero() {
			u.episode = failure.CompletedAt
		}
		reheld = true
	}
	if reheld {
		e.holdUsageWake(l, u, watch.turn.Completed[0], now)
	}
}

func (e *Engine) usageFailureCovers(
	l *core.Agent, r *core.CodexTurnReport, m *core.Message, failure harnessenv.WakeTurnCompletion,
) bool {
	return failure.Cause == harnessenv.CodexCauseUsageLimit && failure.CompletedAt.Equal(r.CompletedAt) &&
		e.senderWakeMail(l, m) && e.state.UnreadMailboxMail(m, l.ID)
}

// A settled ordinary path needs no sender update. Retire only obsolete
// held-news cache entries, without inventing a new "check settled" notice.
func (e *Engine) retireUsageHeldNotices(u *codexUsageWake) {
	for id := range u.items {
		m := e.state.Messages[id]
		if m == nil {
			continue
		}
		for i := range e.notices[m.From] {
			n := &e.notices[m.From][i]
			if n.Msg == id && n.Kind == senderUsageWake {
				n.Delivered = true
			}
		}
	}
}
