// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"iter"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/wakeexec"
)

// activeInbox is the same recipient view for explicit reads and wake status.
// Delivery and acknowledgement are still recorded by their own paths.
func (e *Engine) activeInbox(agent string) iter.Seq[*core.Message] {
	return func(yield func(*core.Message) bool) {
		for _, m := range e.state.Inbox(agent) {
			if (m.State == core.MsgStatePending || m.State == core.MsgStateDelivered) && !yield(m) {
				return
			}
		}
	}
}

// A digest has already named the supplied items. Exclude them before
// counting or sampling the serials for its Pending line.
func (e *Engine) mailboxPendingStatus(agent string, shown ...[]string) *wakeexec.PendingStatus {
	var shownKeys map[string]bool
	for _, group := range shown {
		if len(group) > 0 && shownKeys == nil {
			shownKeys = make(map[string]bool, len(group))
		}
		for _, key := range group {
			shownKeys[key] = true
		}
	}
	skip := func(serial uint64) bool { return len(shownKeys) > 0 && shownKeys[noticeKey(agent, serial)] }
	var status wakeexec.PendingStatus
	for m := range e.activeInbox(agent) {
		switch {
		case m.Consumed || skip(m.Serial):
		case m.Type == core.MsgQuestion:
			status.Questions.Add(m.Serial)
		case m.Type == core.MsgRequest:
			status.Approvals.Add(m.Serial)
		case e.messagePresented(agent, m):
			status.Unacknowledged.Add(m.Serial)
		default:
			status.Unread.Add(m.Serial)
		}
	}
	for _, a := range e.state.Unacked(agent) {
		if !skip(a.Serial) {
			status.Announcements.Add(a.Serial)
		}
	}
	e.eachOutstandingUpdate(agent, skip, status.Updates.Add)
	if status.Count() == 0 {
		return nil
	}
	return &status
}

func (e *Engine) hookPendingStatus(event, agent string, primary ...[]string) *wakeexec.PendingStatus {
	switch event {
	case "SessionStart", "Stop", "SubagentStop":
		return e.mailboxPendingStatus(agent, primary...)
	default:
		return nil
	}
}

// Command and app headlines carry a kind, without listing mailbox items.
// Include the serials in a mixed mailbox, and keep a one-item wake's headline
// sufficient when its only item is the subject (including on a retry).
func (e *Engine) pendingStatusForWake(agent string, serial uint64, now time.Time) *wakeexec.PendingStatus {
	if e.state == nil {
		return nil
	}
	status := e.mailboxPendingStatus(agent)
	if status == nil || status.Count() > 1 {
		return status
	}
	if serial != 0 {
		return e.mailboxPendingStatus(agent, []string{noticeKey(agent, serial)})
	}
	keys := e.deliveryKeysAt(agent, now)
	for i, key := range keys {
		_, keys[i], _ = strings.Cut(key, ":")
	}
	return e.mailboxPendingStatus(agent, keys)
}
