// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"fmt"
	"strings"

	"github.com/agenxy/dibs/internal/engine"
)

func (d *diagnosis) checkHumanBinding() {
	var health engine.HumanBindingHealth
	if err := get("/api/human-binding-status", &health); err != nil {
		return
	}
	if health.BlocksActions {
		d.warn("operator mailbox requires a binding", engine.HumanBindingHint)
	} else if health.ExtraRows != 0 {
		d.note(fmt.Sprintf("%d additional historical operator mailbox rows remain reserved", health.ExtraRows))
	}
}

func (d *diagnosis) checkAgentCredentialInventory() {
	var inventory engine.CredentialInventory
	if err := get("/api/agent-credentials", &inventory); err != nil {
		return
	}
	summary := fmt.Sprintf("%d agents with explicit or unconfirmed credentials", inventory.ExplicitCount)
	if len(inventory.ExplicitNames) > 0 {
		summary += " · " + strings.Join(inventory.ExplicitNames, ", ")
	}
	if inventory.ExplicitRemaining > 0 {
		summary += fmt.Sprintf(" (+%d more)", inventory.ExplicitRemaining)
	}
	d.note(summary)
}
