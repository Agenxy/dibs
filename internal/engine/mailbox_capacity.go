// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func (e *Engine) prepareMailboxCapacity(op *core.Op, now time.Time) error {
	if op.Kind != core.OpSendMessage && op.Kind != core.OpProjectLeaveRequest {
		return nil
	}
	op.MailboxCapacity, op.MailboxUnreadOnly = true, true
	err := e.state.Admit(op)
	if errors.Is(err, core.ErrMailboxFull) {
		e.escalateMailboxFull(op.To, now)
	}
	return err
}

// A capacity refusal has no delivered envelope of its own. Reference the oldest
// blocking ask; copy neither the refused body nor caller-supplied alert text.
func (e *Engine) escalateMailboxFull(recipient string, now time.Time) {
	if recipient == e.humanRowLocked() || e.state.OpenMailboxFullEpisode(recipient) != nil {
		return
	}
	var source *core.Message
	for _, m := range e.state.MailTo(recipient) {
		if m.Type == core.MsgNotify || !e.state.UnreadMailboxMail(m, recipient) {
			continue
		}
		if !e.mailBelongsTo(m, e.state.Agents[recipient]) {
			continue
		}
		if source == nil || m.Serial < source.Serial {
			source = m
		}
	}
	if source == nil {
		return
	}
	op := &core.Op{
		Kind: core.OpMailboxFullEpisode, MsgSerial: source.Serial, To: e.stalledWorkCoordinator(recipient, ""),
	}
	if err := e.state.Admit(op); err != nil {
		slog.Error("could not admit mailbox contact alert", "err", err)
		return
	}
	if _, err := e.applyAndLedger(op, now); err != nil {
		slog.Error("could not record mailbox contact alert", "err", err)
	}
}

// The open episode survives snapshots even after its notice events leave the ring.
func (e *Engine) rebuildMailboxFullNotices() {
	if e.state == nil {
		return
	}
	for _, serial := range slices.Sorted(maps.Keys(e.state.Contacts)) {
		c := e.state.Contacts[serial]
		if c.Reason != core.ContactMailboxEpisode || !c.ResolvedAt.IsZero() || e.state.Agents[c.Recipient].Retired() {
			continue
		}
		for _, recipient := range []string{c.Recipient, e.stalledWorkCoordinator(c.Recipient, "")} {
			l := e.state.Agents[recipient]
			if l.Retired() || c.Serial <= max(l.CreatedSerial, l.ContactNoticeReadAt) {
				continue
			}
			e.noteEvent(core.Event{
				Type: "mailbox.full", Agent: c.Recipient, To: l.ID, Serial: c.Serial, TS: c.WindowStart,
			})
		}
	}
}

func mailboxFullNoticeText(ev core.Event) string {
	if ev.To == ev.Agent {
		return "Your mailbox is full. Call inbox() to free unread capacity."
	}
	return fmt.Sprintf("%q's mailbox is full. Ask the recipient to call inbox(), or coordinate a reroute.", ev.Agent)
}
