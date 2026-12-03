// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"slices"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func durableContactNotice(kind string) bool {
	return kind == "contact.escalated" || kind == "mailbox.full"
}

// The escalation's first event serial is its contact serial. Resolution makes
// that reachability warning obsolete, independently of whether the coordinator
// read it. This is derived from replayed state, not a fabricated read receipt.
func (e *Engine) contactNoticeObsolete(agent string, n notice) bool {
	if !durableContactNotice(n.Kind) || e.state == nil {
		return false
	}
	c := e.state.Contacts[n.Serial]
	if n.Kind == "mailbox.full" {
		return c == nil || !c.ResolvedAt.IsZero()
	}
	return c == nil || !c.ResolvedAt.IsZero() || (n.Msg == 0 &&
		(!e.contactSenderPending(agent, c.Serial) || e.senderContactWithdrawn(agent, c.Serial)))
}

// Authenticated pulls and delivering hooks call this after rendering updates.
// Reading reachability news consumes that notice, not the source mail or the
// contact's independent human delivery. Other generic notices keep their rules.
func (e *Engine) consumeContactNotices(agent string, shown map[uint64]bool, now time.Time) error {
	var through uint64
	for serial := range shown {
		through = max(through, serial)
	}
	l := e.state.Agents[agent]
	if l != nil && through > l.ContactNoticeReadAt {
		op := &core.Op{Kind: core.OpActivityCheckpoint, Token: l.Token, ContactNoticeThroughSerial: through}
		if err := e.state.Admit(op); err != nil {
			return err
		}
		if _, err := e.applyAndLedger(op, now); err != nil {
			return err
		}
	}
	kept := slices.DeleteFunc(e.notices[agent], func(n notice) bool {
		return durableContactNotice(n.Kind) && shown[n.Serial]
	})
	if len(kept) == 0 {
		delete(e.notices, agent)
	} else {
		e.notices[agent] = kept
	}
	return nil
}

// A hook's session capability spends only notices in its delivered digest.
// Socket writes have no receipt; merely building or throttling their offer
// must never advance the durable read prefix.
func (e *Engine) consumePresentedContactNotices(agent string, keys []string, now time.Time) error {
	shown := map[uint64]bool{}
	for _, n := range e.takeNotices(agent) {
		if durableContactNotice(n.Kind) && slices.Contains(keys, noticeKey(agent, n.Serial)) {
			shown[n.Serial] = true
		}
	}
	return e.consumeContactNotices(agent, shown, now)
}

func (e *Engine) contactSenderPending(sender string, contact uint64) bool {
	for _, m := range e.state.Messages {
		if m.ContactEscalatedAt == contact && m.From == sender && m.State == core.MsgStatePending &&
			!m.Consumed && m.ContactEligible() {
			return true
		}
	}
	return false
}

// At most one warning per sender per episode while the withdrawn source is
// retained. Restart after retention drops that source can repeat one sender
// warning; we intentionally do not persist a separate dismissal set.
func (e *Engine) senderContactWithdrawn(sender string, contact uint64) bool {
	var through uint64
	for _, m := range e.state.Messages {
		if m.ContactEscalatedAt == contact && m.From == sender && m.State == core.MsgStateWithdrawn {
			through = max(through, m.RespondedAt)
		}
	}
	if through == 0 {
		return false
	}
	for _, m := range e.state.Messages {
		if m.ContactEscalatedAt == contact && m.From == sender && m.Serial < through &&
			m.State == core.MsgStatePending && !m.Consumed && m.ContactEligible() {
			return false
		}
	}
	return true
}
