// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func contactBindingOf(l *core.Agent) core.ContactBinding {
	binding := core.ContactBinding{
		Session: wakeSessionOf(l), Thread: threadIDOf(l), Harness: wakeHarness(l), Surface: surfaceOf(l),
	}
	if l.Agent != nil {
		binding.HostID = l.Agent.HostID
	}
	return binding
}

// Only the writer makes this choice. In particular a settled contact is not
// opened again, even after the contact row itself ages out of the audit view.
// A suppressed alert makes no change to its source mail.
func (e *Engine) recordBindingContact(l *core.Agent, op *core.Op, now time.Time) (core.Result, error) {
	legacy := e.state.Contacts[op.ContactSerial]
	joiningLegacy := op.Kind == core.OpContactJoin && l.ContactAlerts == nil &&
		legacy != nil && legacy.Reason == op.ContactReason
	if !joiningLegacy {
		binding := contactBindingOf(l)
		serial := l.ContactAlerts.AlertFor(binding, op.ContactReason)
		if serial != 0 {
			c := e.state.Contacts[serial]
			if c == nil || !c.ResolvedAt.IsZero() {
				return core.Result{"ok": true, "deduplicated": true}, nil
			}
		}
		op.ContactBinding, op.ContactSerial = &binding, serial
		op.Kind = core.OpContactEscalate
		if op.ContactReason != "" {
			op.Kind = core.OpContactDiagnosed
		}
	}
	if err := e.state.Admit(op); err != nil {
		return nil, err
	}
	return e.applyAndLedger(op, now)
}
