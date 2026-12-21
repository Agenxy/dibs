// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"slices"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// CredentialInventory contains names and counts only. Older rows lack
// bridge custody evidence and remain in the explicit-or-unconfirmed list.
type CredentialInventory struct {
	ExplicitCount int      `json:"explicit_count"`
	ExplicitNames []string `json:"explicit_names"`
}

func (e *Engine) rotateOwnCredentials(op *core.Op, now time.Time) (core.Result, error) {
	if e.isTheHuman(op.To) {
		return nil, core.ErrHumanIdentity
	}
	if !e.allow(op.To, now) {
		return nil, core.ErrRateLimited
	}
	return e.applyAndLedger(op, now)
}

// AgentCredentialInventory reports mailbox names for which private custody is unconfirmed.
func (e *Engine) AgentCredentialInventory(ctx context.Context) (CredentialInventory, error) {
	result, err := e.query(ctx, func() core.Result {
		names := []string{}
		for _, agent := range e.state.Agents {
			if agent.Status != core.StatusClosed && !agent.BridgeCredentialCustody && !e.isTheHuman(agent.ID) {
				names = append(names, agent.Name)
			}
		}
		slices.Sort(names)
		return core.Result{"inventory": CredentialInventory{ExplicitCount: len(names), ExplicitNames: names}}
	})
	if err != nil {
		return CredentialInventory{}, err
	}
	inventory, _ := result["inventory"].(CredentialInventory)
	return inventory, nil
}
