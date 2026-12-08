// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"fmt"
	"sort"

	"github.com/agenxy/dibs/internal/core"
)

func withdrawalNotice(ev core.Event) string {
	kind := core.MsgRequest // historical events before question withdrawal
	if ev.Data["message_type"] == core.MsgQuestion {
		kind = core.MsgQuestion
	}
	n := ev.Data["msg_serial"]
	text := fmt.Sprintf("%s withdrew %s %v; read_mail(%v) has the reason and clears this", ev.Agent, kind, n, n)
	if n, _ := ev.Data["superseded_by"].(uint64); n != 0 {
		text += fmt.Sprintf(" (superseded by %s %d)", kind, n)
	}
	return text
}

// These receipts belong to the RECIPIENT. Neither the sender's verdict-read
// watermark nor the event ring can replace the envelope's durable ack.
func (e *Engine) rebuildRecipientReceipts() {
	var mail []*core.Message
	for _, m := range e.state.Messages {
		if (m.State == core.MsgStateWithdrawn && !m.Consumed && e.withdrawalReceiptBelongs(m)) ||
			(m.ExpiryReceiptOwed() && m.From != m.To && e.recipientReceiptBelongs(m)) {
			mail = append(mail, m)
		}
	}
	sort.Slice(mail, func(i, j int) bool { return mail[i].VerdictSerial() < mail[j].VerdictSerial() })
	for _, m := range mail {
		if m.ExpiryReceiptOwed() {
			text := expiryReceiptText(m.Type, m.Serial)
			e.pushNoticeKind(m.To, text, m.ExpirySerial, m.Serial, true, m.TerminalAt, "message."+m.State)
			continue
		}
		ev := core.Event{
			Agent: m.WithdrawnBy, To: m.To,
			Data: map[string]any{"msg_serial": m.Serial, "superseded_by": m.SupersededBy, "message_type": m.Type},
		}
		e.pushNoticeKind(m.To, withdrawalNotice(ev), m.RespondedAt, m.Serial, true, m.TerminalAt, "message.withdrawn")
	}
}

func (e *Engine) withdrawalReceiptBelongs(m *core.Message) bool {
	return m != nil && m.Expecting() && e.recipientReceiptBelongs(m)
}

// Expiry and withdrawal receipts belong to the same mailbox incarnation as
// the original ask. A reused name cannot receive an earlier holder's receipt.
func (e *Engine) recipientReceiptBelongs(m *core.Message) bool {
	l := e.state.Agents[m.To]
	return !l.Retired() && (l.CreatedSerial == 0 || m.Serial >= l.CreatedSerial || e.state.AdoptedFor(m, l.ID))
}

func expiryReceiptText(kind string, serial uint64) string {
	return fmt.Sprintf("The %s you received (msg %d) expired. Call ack(%d) to clear it.", kind, serial, serial)
}
