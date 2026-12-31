// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"slices"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func durableContactNotice(kind string) bool {
	return kind == "contact.escalated" || kind == "mailbox.full" || kind == core.EventClaudeColdOffered
}

// The escalation's first event serial is its contact serial. Resolution makes
// that reachability warning obsolete, independently of whether the coordinator
// read it. This is derived from replayed state, not a fabricated read receipt.
func (e *Engine) contactNoticeObsolete(agent string, n notice) bool {
	if !durableContactNotice(n.Kind) || e.state == nil {
		return false
	}
	if n.Kind == core.EventClaudeColdOffered {
		return !e.state.ColdClaudeContact.IncludesNotice(n.Serial)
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
