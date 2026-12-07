// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "strings"

// InvitationHostPrefix is the transport-established host namespace for guests.
const InvitationHostPrefix = "invite:"

// Invited reports whether the agent registered through an invitation.
func (l *Agent) Invited() bool {
	return l != nil && l.Agent != nil && strings.HasPrefix(l.Agent.HostID, InvitationHostPrefix)
}

func (l *Agent) noteGuestMailRead() {
	if l.Invited() {
		l.GuestMailRead = true
	}
}

// RestoreGuestMailReads reconstructs read evidence still present in a legacy
// snapshot. A compacted receipt that the snapshot never retained is unknown.
func (s *State) RestoreGuestMailReads() {
	for _, m := range s.Messages {
		if m == nil {
			continue
		}
		l := s.Agents[m.To]
		if !l.Invited() || l.GuestMailRead || !s.ownMailboxMessage(m, l) {
			continue
		}
		if max(m.DeliveredAt, m.AckedAt, m.RespondedAt) > max(l.CreatedSerial, m.AdoptedAt) {
			l.GuestMailRead = true
		}
	}
}
