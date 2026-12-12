// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// ReportClientDrift sends a durable notice from the daemon to the operator
// and the board's admins. An episode retry reuses each recipient's mail ID.
func (e *Engine) ReportClientDrift(ctx context.Context, kind, episode, body string) error {
	_, err := e.query(ctx, func() core.Result {
		now := time.Now()
		reporter := e.state.Agents[e.dibsRowLocked()]
		if reporter == nil || reporter.Token == "" || reporter.Status != core.StatusActive {
			res, err := e.exec(dibsRegistration(), now)
			_, token, err := dibsRegistrationResult(res, err)
			if err != nil {
				return core.Result{"error": err}
			}
			reporter = e.state.AgentByToken(token)
		}
		humanNotice := clientDriftMail(reporter, kind, episode, body, core.HumanActor, 0)
		humanNotice.RequestPriority = "high"
		_, humanErr := e.exec(humanNotice, now)
		adminErr := e.reportClientDriftToAdmins(reporter, kind, episode, body, now)
		if err := errors.Join(humanErr, adminErr); err != nil {
			return core.Result{"error": err}
		}
		return nil
	})
	return err
}

func (e *Engine) reportClientDriftToAdmins(reporter *core.Agent, kind, episode, body string, now time.Time) error {
	human := e.humanRowLocked()
	var failures []error
	for _, id := range slices.Sorted(maps.Keys(e.state.Agents)) {
		recipient := e.state.Agents[id]
		if id == human || id == reporter.ID || !e.state.Answerable(id) || !recipient.IsAdmin() {
			continue
		}
		// The writer selected a specific identity. Admit the address
		// directly so even an admin named "human" keeps their own mailbox.
		op := clientDriftMail(reporter, kind, episode, body, id, recipient.CreatedSerial)
		if err := e.state.Admit(op); err != nil {
			failures = append(failures, err)
			continue
		}
		if _, err := e.applyAndLedger(op, now); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func clientDriftMail(reporter *core.Agent, kind, episode, body, recipient string, created uint64) *core.Op {
	digest := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%s\x00%d", kind, episode, recipient, created))
	return &core.Op{
		Kind: core.OpSendMessage, Token: reporter.Token, AgentID: reporter.ID, To: recipient,
		MsgType: core.MsgNotify, Body: body, OpID: fmt.Sprintf("client-drift:%x", digest),
		MailboxCapacity: true, MailboxUnreadOnly: true,
	}
}
