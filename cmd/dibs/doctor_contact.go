// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"fmt"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

type contactAlertDiagnostic struct {
	core.ContactEscalation
	DeliveryFailure string `json:"delivery_failure"`
	RetryExhausted  bool   `json:"retry_exhausted"`
}

type claudeColdDiagnostic struct {
	Serial uint64    `json:"serial"`
	Since  time.Time `json:"since"`
	Seats  []struct {
		Agent   string `json:"agent"`
		Name    string `json:"name"`
		OpenURL string `json:"open_url"`
	} `json:"seats"`
}

func (c *claudeColdDiagnostic) summary() string {
	noun := "seats"
	if len(c.Seats) == 1 {
		noun = "seat"
	}
	return fmt.Sprintf("%d Claude Desktop %s cold since %s", len(c.Seats), noun, c.Since.Format(time.RFC3339))
}

func (c *claudeColdDiagnostic) printBoard() {
	if c == nil || len(c.Seats) == 0 {
		return
	}
	fmt.Println(c.summary())
	for _, seat := range c.Seats {
		fmt.Printf("  %s  %s\n", seat.Name, seat.OpenURL)
	}
}

func checkContactDeliveryFailures(b *boardView, warn fixFn) {
	if cold := b.ClaudeColdContact; cold != nil && len(cold.Seats) != 0 {
		warn(cold.summary(), "open the affected sessions from the Dibs board or use the links printed by dibs board")
	}
	for _, c := range b.ContactAlerts {
		if c.RetryExhausted {
			warn(fmt.Sprintf("human notification for %s failed twice: %s", c.Recipient, c.DeliveryFailure),
				"read the board's contact alert; enable desktop notifications or attach dibs human-relay. "+
					"Dibs will not retry on a timer again.")
		}
	}
}
