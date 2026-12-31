// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "time"

// ContactBinding is the route identity observed by the writer. Friendly host
// labels, process lifetimes, credentials and activity do not change it.
type ContactBinding struct {
	HostID  string `json:"host_id,omitempty"`
	Session string `json:"session,omitempty"`
	Thread  string `json:"thread,omitempty"`
	Harness string `json:"harness,omitempty"`
	Surface string `json:"surface,omitempty"`
}

// ContactAlertHistory is bounded to the seat's most recently alerted binding
// and the finite set of contact reasons. Alerts outlive resolved or pruned
// contact details. Their serials do not imply that a desktop post succeeded.
type ContactAlertHistory struct {
	Binding ContactBinding
	Alerts  map[ContactReason]uint64
}

// AlertFor returns the recorded alert serial for this binding and reason.
func (h *ContactAlertHistory) AlertFor(binding ContactBinding, reason ContactReason) uint64 {
	if h == nil || h.Binding != binding {
		return 0
	}
	return h.Alerts[reason]
}

// HasContactAlertData reports whether a snapshot needs the binding alert fence.
func (s *State) HasContactAlertData() bool {
	for _, agent := range s.Agents {
		if agent != nil && (agent.ContactAlerts != nil || agent.AntigravityApprovalAlert != nil) {
			return true
		}
	}
	for _, message := range s.Messages {
		if message != nil && message.ClaudeRelayOffered {
			return true
		}
	}
	for _, contact := range s.Contacts {
		if contact.BindingScoped {
			return true
		}
	}
	return false
}

func (s *State) admitBindingContact(op *Op, m *Message, recipient *Agent) error {
	serial := recipient.ContactAlerts.AlertFor(*op.ContactBinding, op.ContactReason)
	if serial == op.ContactSerial {
		if serial == 0 {
			return nil
		}
		c := s.Contacts[serial]
		if c != nil && c.Recipient == m.To && c.Reason == op.ContactReason && c.ResolvedAt.IsZero() {
			return nil
		}
	}
	return errf("E_BAD_CONTACT", "use the existing open alert for the current binding and diagnosis",
		"contact alert selection changed")
}

// Apply follows the writer's recorded choice to open or extend this alert.
// Legacy operations enter the original window-based fold in contact.go.
func (s *State) applyBindingContact(op *Op, m *Message, reason ContactReason, now time.Time) (Result, []Event, error) {
	if op.ContactSerial != 0 {
		return s.applyContactJoin(op, now)
	}
	recipient := s.Agents[m.To]
	binding := *op.ContactBinding
	if recipient.ContactAlerts == nil || recipient.ContactAlerts.Binding != binding {
		recipient.ContactAlerts = &ContactAlertHistory{Binding: binding, Alerts: map[ContactReason]uint64{}}
	}
	serial := s.Serial + 1
	recipient.ContactAlerts.Alerts[reason] = serial
	c := &ContactEscalation{
		Reason: reason, Serial: serial, Recipient: m.To, OldestSerial: m.Serial,
		HighWater: m.Serial, Count: 1, WindowStart: now,
		BindingScoped: true,
	}
	return s.recordNewContact(c, m, nil, now)
}
