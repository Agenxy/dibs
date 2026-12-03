// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import "fmt"

func checkMailboxCapacity(b *boardView, warn fixFn) {
	for _, a := range b.Agents {
		c := a.MailboxCapacity
		if c == nil {
			continue
		}
		if c.NearCapacity {
			warn(fmt.Sprintf("%s mailbox capacity %d/%d unread (%d announced FYIs retained separately)",
				a.ID, c.Depth, c.Limit, c.AnnouncedFYIs), c.Hint)
		}
		if c.NearAcceptedCapacity {
			warn(fmt.Sprintf("%s accepted work %d/%d", a.ID, c.AcceptedDebt, c.AcceptedLimit), c.Hint)
		}
	}
}
