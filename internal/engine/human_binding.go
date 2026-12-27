// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"strings"

	"github.com/agenxy/dibs/internal/core"
)

// HumanBindingHint names the corrective command in daemon and CLI diagnostics.
const HumanBindingHint = "stop the board and run dibd -dir <profile> -preview-human-binding <row-id>. " +
	"Review the counts, then run dibd -dir <profile> -bind-human <row-id> -human-binding-cut <cut>"

// HumanBindingHealth reports the operator mailbox's availability and the
// number of additional historical rows in its reserved namespace.
type HumanBindingHealth struct {
	ExtraRows     int  `json:"extra_rows"`
	BlocksActions bool `json:"blocks_actions"`
}

func humanBindingRequired() error {
	return &core.Error{
		Code: "E_HUMAN_BINDING",
		Msg:  "the board's operator mailbox needs an explicit binding",
		Hint: HumanBindingHint,
	}
}

func (e *Engine) humanBindingHealthLocked() HumanBindingHealth {
	id := e.humanRowLocked()
	extra := make(map[string]bool)
	for nonce, owner := range e.state.Nonces {
		if owner != id && strings.HasPrefix(nonce, "human:") && e.state.Agents[owner] != nil {
			extra[owner] = true
		}
	}
	blocks := id == "" && (len(extra) > 0 || e.state.HumanBinding != nil)
	return HumanBindingHealth{ExtraRows: len(extra), BlocksActions: blocks}
}

// HumanBindingHealth reports counts and readiness without returning an identity
// or any credential. It is available before startup and while serving.
func (e *Engine) HumanBindingHealth(ctx context.Context) (HumanBindingHealth, error) {
	r, err := e.query(ctx, func() core.Result {
		return core.Result{"health": e.humanBindingHealthLocked()}
	})
	if err != nil {
		return HumanBindingHealth{}, err
	}
	return r["health"].(HumanBindingHealth), nil
}

// LegacyServingHumanNonce identifies the legacy row of the account running the
// command. The offline command must run as the account that will serve the board.
func LegacyServingHumanNonce() string { return humanNonce() }
