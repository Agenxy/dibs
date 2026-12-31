// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"log/slog"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func queuedContactDiagnosis(reason core.ContactReason) bool {
	return reason == core.ContactQueueInterrupted || reason == core.ContactQueueStateUnknown
}

// The writer records the episode choice in the existing contact join op.
// An old ledger's time-window escalations keep their original fold.
func (e *Engine) queuedContactEpisode(
	l *core.Agent, reason core.ContactReason, lastStart, now time.Time,
) (uint64, error) {
	if !queuedContactDiagnosis(reason) {
		return 0, nil
	}
	latest := e.latestQueueContact(l)
	if latest == nil || !latest.ResolvedAt.IsZero() {
		return 0, nil
	}
	if l.ContactAlerts.AlertFor(contactBindingOf(l), reason) == latest.Serial {
		return latest.Serial, nil
	}
	// A time ahead of this observation cannot establish a later turn.
	if latest.Reason == reason && (lastStart.After(now) || !lastStart.After(latest.WindowStart)) {
		return latest.Serial, nil
	}
	// A later turn start or changed diagnosis ends this episode. An app
	// restart can leave the same queue stranded without either change.
	op := &core.Op{Kind: core.OpContactResolved, ContactSerial: latest.Serial}
	if err := e.state.Admit(op); err != nil {
		return 0, err
	}
	if _, err := e.applyAndLedger(op, now); err != nil {
		slog.Error("could not resolve superseded queue contact", "contact", latest.Serial, "err", err)
		return 0, err
	}
	return 0, nil
}

func (e *Engine) latestQueueContact(l *core.Agent) *core.ContactEscalation {
	var latest *core.ContactEscalation
	for _, c := range e.state.Contacts {
		if c.Recipient == l.ID && c.Serial >= l.CreatedSerial && queuedContactDiagnosis(c.Reason) &&
			(latest == nil || c.Serial > latest.Serial) {
			latest = c
		}
	}
	return latest
}
