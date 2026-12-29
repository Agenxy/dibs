// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"iter"
	"slices"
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

func (e *Engine) mailboxPendingStatus(agent string, primary ...[]string) *wakeexec.PendingStatus {
	var status wakeexec.PendingStatus
	var soleSerial uint64
	add := func(group *wakeexec.PendingItems, serial uint64) {
		group.Add(serial)
		soleSerial = serial
	}
	for m := range e.activeInbox(agent) {
		switch {
		case m.Consumed:
		case m.Type == core.MsgQuestion:
			add(&status.Questions, m.Serial)
		case m.Type == core.MsgRequest:
			add(&status.Approvals, m.Serial)
		case e.messagePresented(agent, m):
			add(&status.Unacknowledged, m.Serial)
		default:
			add(&status.Unread, m.Serial)
		}
	}
	for _, a := range e.state.Unacked(agent) {
		add(&status.Announcements, a.Serial)
	}
	e.eachOutstandingUpdate(agent, func(serial uint64) { add(&status.Updates, serial) })
	switch status.Count() {
	case 0:
		return nil
	case 1:
		key := noticeKey(agent, soleSerial)
		if slices.ContainsFunc(primary, func(keys []string) bool { return slices.Contains(keys, key) }) {
			return nil
		}
	}
	return &status
}

func (e *Engine) hookPendingStatus(event, agent string, primary ...[]string) *wakeexec.PendingStatus {
	switch event {
	case "SessionStart":
		return e.mailboxPendingStatus(agent)
	case "Stop", "SubagentStop":
		return e.mailboxPendingStatus(agent, primary...)
	default:
		return nil
	}
}

// A retry is planned from outstanding mail rather than a stored arrival event.
// Its single current item is still the wake's subject, not extra status.
func (e *Engine) pendingStatusForWake(agent string, serial uint64, now time.Time) *wakeexec.PendingStatus {
	if e.state == nil {
		return nil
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
