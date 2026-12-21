// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

// A parent serial is the bounded, body-free alternative to reading every
// report. Reuse the explicit read op: an acknowledgement here neither consumes
// the envelope nor accepts work, and historical ack operations fold unchanged.
func (e *Engine) handleMessageAck(
	op *core.Op, actor *core.Agent, process harnessenv.SessionProcess, now time.Time,
) (core.Result, error, bool) {
	if actor == nil || op.Kind != core.OpAckMessage {
		return nil, nil, false
	}
	if res, err, handled := e.ackSenderWakeNotice(op, actor, process, now); handled {
		return res, err, true
	}
	m := e.state.Messages[op.MsgSerial]
	sender, handled := parentOutcomeAckTarget(actor, m)
	if !handled {
		return nil, nil, false
	}
	if allowed, _ := core.MessageAccess(op.MsgSerial, m, actor); !allowed {
		return nil, core.ErrNoMessage(op.MsgSerial, actor.TruncatedBefore), true
	}
	if !m.Terminal() {
		return nil, &core.Error{
			Code: "E_NOT_TERMINAL", Msg: "this sent message has no outcome to acknowledge yet",
			Hint: "wait for a response; read_mail can still show the original message",
		}, true
	}
	through, field := m.LatestOutcomeSerial(), "outcome_read_serial"
	if !sender {
		through, field = m.LatestReviewSerial(), "review_read_serial"
	}
	if through != 0 {
		if _, err := e.applyAndLedger(&core.Op{
			Kind: core.OpOutcomeRead, Token: op.Token,
			MsgSerial: m.Serial, OutcomeThroughSerial: through,
		}, now); err != nil {
			return nil, err, true
		}
	}
	e.clearNoticesFor(actor.ID, m.Serial)
	if err := e.noteAuthenticatedContact(actor, process, now); err != nil {
		return nil, err, true
	}
	read := m.OutcomeReadAt
	if !sender {
		read = m.ReviewReadAt
	}
	return core.Result{"ok": true, "state": m.State, "msg_serial": m.Serial, field: read}, nil, true
}

func parentOutcomeAckTarget(actor *core.Agent, m *core.Message) (sender, handled bool) {
	if m == nil || (m.Type != core.MsgRequest && m.Type != core.MsgQuestion) {
		return false, false
	}
	if m.To == actor.ID && core.IsExpiryEvent("message."+m.State) && (!m.Consumed || m.From != actor.ID) {
		return false, false // let the recipient consume the expired envelope
	}
	if m.From == m.To && !m.Terminal() {
		return false, false // a self-addressed incoming ask can still be acknowledged
	}
	sender = m.From == actor.ID
	// A withdrawn request is the recipient's withdrawal receipt, not a
	// review of its completed work. Let the ordinary ack consume it, just
	// as for a withdrawn question; the sender's own outcome is independent.
	reviews := m.To == actor.ID && m.Type == core.MsgRequest && m.Terminal() && m.State != core.MsgStateWithdrawn
	return sender, sender || reviews
}
