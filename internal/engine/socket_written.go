// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"strconv"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// Socket transport dedup must never affect the shared actionable rule used
// by Stop and reconnect delivery: a write is not receiver acceptance.
func (e *Engine) hasUnwrittenSocketCause(l *core.Agent, now time.Time) bool {
	if e.hasUnwrittenSocketAnnouncement(l.ID) {
		return true
	}
	wanted := map[string]bool{}
	for _, key := range e.unwrittenSocketKeys("mail:", e.wakeKeys(l.ID, now)) {
		wanted[key] = true
	}
	for _, m := range e.state.Inbox(l.ID) {
		if wanted[noticeKey(l.ID, m.Serial)] && e.socketActionableMessage(m) {
			return true
		}
	}
	for _, n := range e.takeNotices(l.ID) {
		if !e.socketWritten["notice:"+noticeKey(l.ID, n.Serial)] && e.noticeDue(l.ID, n) &&
			e.socketActionableNotice(n) {
			return true
		}
	}
	return false
}

func (e *Engine) hasUnwrittenSocketAnnouncement(agent string) bool {
	for _, a := range e.state.Unacked(agent) {
		key := "announcement:" + noticeKey(agent, a.Serial)
		if !e.socketWritten[key] && !e.hasPresentation(agent, key) {
			return true
		}
	}
	return false
}

// A write receipt deduplicates bytes only. It must not spend the model's
// presentation or consume mail: held peers retain their Stop fallback.
func (e *Engine) noteSocketWritten(offer socketOffer) {
	if e.socketWritten == nil {
		e.socketWritten = map[string]bool{}
	}
	for kind, keys := range map[string][]string{
		"mail:": offer.mail, "notice:": offer.notices, "announcement:": offer.announcements,
	} {
		for _, key := range keys {
			e.socketWritten[kind+key] = true
		}
	}
}

func (e *Engine) unwrittenSocketKeys(kind string, keys []string) []string {
	var out []string
	for _, key := range keys {
		if !e.socketWritten[kind+key] {
			out = append(out, key)
		}
	}
	return out
}

const writtenPruneEvery = 30 * time.Second

// Bound the derived receipt view to retained coordination items. A restart
// loses these transport receipts, never mail or the one-writer claims.
func (e *Engine) pruneSocketWritten() {
	// A BOUND, NOT A RULE, so it runs when there is something to bound and
	// not every second. Every key carries the serial of the item it records,
	// and serials are never reused, so a key that outlives its item cannot
	// match anything later: pruning late costs memory and nothing else. It
	// was run on every tick and rebuilt every retained item of every row to
	// do it, which was most of an idle daemon's CPU.
	now := time.Now()
	receipts := len(e.socketWritten) + len(e.commandWritten) + len(e.nativeUnknown) +
		len(e.restartWakes.items) + len(e.restartWakes.presented)
	if receipts == 0 ||
		now.Sub(e.writtenPrunedAt) < writtenPruneEvery {
		e.pruneCommandEpochs()
		return
	}
	e.writtenPrunedAt = now
	live := map[string]bool{}
	for id, row := range e.state.Agents {
		if row.Retired() {
			continue
		}
		for _, m := range e.state.Inbox(id) {
			live["mail:"+noticeKey(id, m.Serial)] = true
		}
		e.keepLiveNoticeReceipts(id, live)
		for _, a := range e.state.Unacked(id) {
			live["announcement:"+id+"\x00"+strconv.FormatUint(a.Serial, 10)] = true
		}
	}
	e.pruneCommandWritten(live)
	e.pruneRestartWakes(live)
	for key := range e.socketWritten {
		if !live[key] {
			delete(e.socketWritten, key)
		}
	}
}

func (e *Engine) keepLiveNoticeReceipts(agent string, live map[string]bool) {
	for _, n := range e.takeNotices(agent) {
		live["notice:"+noticeKey(agent, n.Serial)] = true
		if len(e.restartWakes.items)+len(e.restartWakes.presented) > 0 {
			live[restartNoticeKey(agent, n)] = true
		}
	}
	for _, group := range e.outcomeGroups(agent) {
		for _, unit := range group.units {
			live["notice:"+noticeKey(agent, unit.serial)] = true
			live[restartNoticeKey(agent, noticeFromOutcome(group, unit))] = true
		}
	}
}
