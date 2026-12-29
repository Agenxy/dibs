// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// credentialAgent resolves a credential presented to the writer. The private
// recovery clock must see successful lookups even when the operation declines
// to perform an action or does not count as model activity.
func (e *Engine) credentialAgent(token string) *core.Agent {
	return e.observeCredential(e.state.AgentByToken(token))
}

func (e *Engine) credentialNonce(nonce string) *core.Agent {
	if nonce == "" {
		return nil
	}
	return e.observeCredential(e.state.Agents[e.state.Nonces[nonce]])
}

func (e *Engine) observeCredential(row *core.Agent) *core.Agent {
	if row != nil {
		e.recoveryClock.noteContact(row, time.Now())
	}
	return row
}
