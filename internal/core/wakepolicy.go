// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

// WakeCause is the interruption a unit of mail may justify. Presentation
// on a natural activation is independent of this classification.
type WakeCause uint8

// Wake classes go from deferred information to an actionable obligation.
const (
	WakePassive WakeCause = iota
	WakeNormal
	WakeActionRequired
)

// ClassifyWake is shared by event delivery and by the outstanding-mail view.
// requiresAction is the typed obligation on a generated coordination notice.
// A sender's delivery observations never create an obligation.
func ClassifyWake(event string, m *Message, requiresAction bool) WakeCause {
	switch event {
	case "message.sent", "message.adopted":
		return authoredWakeCause(m)
	case "message.approved":
		// On typed requests approval itself performs the promised effect.
		if m != nil && m.Type == MsgRequest && (m.Grant != "" || m.Adopt != "" || m.Merge != nil || m.Recovery != nil) {
			return WakeActionRequired
		}
	case "message.denied", "message.answered", "message.declined", "message.done", "message.withdrawn":
		return WakeActionRequired
	case "wake.usage_limit", "wake.nudge_outcome":
		// The first settled delivery hold is useful news to its
		// sender, not a new obligation. Passive-only policy still defers it.
		return WakeNormal
	case "announcement.pending", "message.review", "contact.escalated", "mailbox.full",
		"wake.turn_stuck", "wake.turn_refused", "agent.accepted_debt_warning", EventClaudeColdOffered:
		if requiresAction {
			return WakeActionRequired
		}
	}
	if IsExpiryEvent(event) {
		return WakeActionRequired
	}
	return WakePassive
}

func authoredWakeCause(m *Message) WakeCause {
	if m == nil {
		return WakePassive
	}
	switch m.Type {
	case MsgNotify:
		if m.ClaudeRelaySession != "" {
			return WakeActionRequired
		}
		if m.EffectivePriority() != "low" {
			return WakeNormal
		}
	case MsgQuestion, MsgRequest, MsgHandoff:
		return WakeActionRequired
	}
	return WakePassive
}

// WakeMailData is the classification evidence on a mail-arrival event.
// Omitted priority retains the historical default of normal.
func (m *Message) WakeMailData() map[string]any {
	data := map[string]any{"msg_type": m.Type, "from": m.From}
	if m.RequestPriority != "" || m.QueuePriority != "" {
		data["priority"] = m.EffectivePriority()
	}
	return data
}

// IsMailEvent is the vocabulary accepted by factual wake envelopes. Whether
// an individual event warrants sending one is decided by ClassifyWake.
func IsMailEvent(evType string) bool {
	switch evType {
	case "message.approved", "message.denied", "message.answered", "message.declined", "message.done",
		"message.withdrawn", "message.sent", "message.adopted":
		return true
	}
	return IsExpiryEvent(evType)
}

// IsExpiryEvent identifies the terminal events for either party to an ask.
func IsExpiryEvent(event string) bool {
	switch event {
	case "message." + MsgStateExpiredSilent, "message." + MsgStateExpiredDormant, "message." + MsgStateExpiredDead:
		return true
	}
	return false
}

// ExpiryReceiptOwed reports whether an expiry cleared a question or request
// the current recipient had already been shown. Unseen mail owes only a
// sender outcome. An earlier recipient's awareness does not transfer.
func (m *Message) ExpiryReceiptOwed() bool {
	if m == nil || m.Consumed || m.ExpirySerial == 0 || !m.Expecting() {
		return false
	}
	switch m.State {
	case MsgStateExpiredSilent, MsgStateExpiredDormant, MsgStateExpiredDead:
		shown := max(m.DeliveredAt, m.AckedAt)
		return shown > 0 && shown >= m.AdoptedAt
	}
	return false
}
