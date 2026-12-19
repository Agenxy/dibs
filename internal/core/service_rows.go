// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "sort"

// ServiceSenderRows is presentation only, never an address or authority lookup.
// Stale grants are visible even if the producer has not attempted another send.
func (s *State) ServiceSenderRows() []Result {
	ids := make([]string, 0, len(s.ServiceSenders))
	for id := range s.ServiceSenders {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	rows := make([]Result, 0, len(ids))
	for _, id := range ids {
		c := s.ServiceSenders[id]
		stale := make([]string, 0)
		for _, recipient := range c.Recipients {
			if !s.Answerable(recipient) || s.Agents[recipient].CreatedSerial != c.RecipientCreated[recipient] {
				stale = append(stale, recipient)
			}
		}
		rows = append(rows, Result{
			"id": c.ID, "name": c.Name, "kind": KindService,
			"recipients": append([]string(nil), c.Recipients...), "revoked": c.Verifier == "",
			"may_alert_human":  c.MayAlertHuman,
			"stale_recipients": stale, "last_send_at": c.LastSendAt, "last_send_serial": c.LastSendSerial,
		})
	}
	return rows
}
