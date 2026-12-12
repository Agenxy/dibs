// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"crypto/subtle"
	"maps"
	"slices"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// WriteBoardLink is entered by the private admin surface or the scoped
// enrollment handler. Revocation and proof redemption share the writer.
func (e *Engine) WriteBoardLink(ctx context.Context, kind string, link core.BoardLink) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		if kind == core.OpLinkRevoke {
			row, ok := e.state.BoardLinkByAlias(link.Alias)
			if !ok {
				return core.Result{"error": core.BoardLinkError()}
			}
			link = row
		}
		now := time.Now()
		op := &core.Op{Kind: kind, BoardLink: &link, LinkObserved: now}
		if kind == core.OpLinkRedeem {
			expected := e.state.BoardLinks[link.ID].InviteVerifier
			op.LinkProofAccepted = expected != "" &&
				subtle.ConstantTimeCompare([]byte(expected), []byte(link.InviteVerifier)) == 1
			link.InviteVerifier = "" // keep proof input out of the recorded op
		}
		if err := e.state.Admit(op); err != nil {
			return core.Result{"error": err}
		}
		res, err := e.applyAndLedger(op, now)
		if err != nil {
			return core.Result{"error": err}
		}
		return res
	})
}

// BoardLinks is the private admin inventory.
func (e *Engine) BoardLinks(ctx context.Context) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		return core.Result{"links": e.state.BoardLinkList(time.Now())}
	})
}

// LinkDirectory authorizes and exports within one writer checkpoint. The
// projection carries addresses and names, without the roles selecting them.
func (e *Engine) LinkDirectory(ctx context.Context, id, peerPin string) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		if err := e.state.AuthorizeBoardLink(id, peerPin); err != nil {
			return core.Result{"error": err}
		}
		human, reporter := e.humanRowLocked(), e.dibsRowLocked()
		rows := []core.Result{}
		for _, agent := range slices.Sorted(maps.Keys(e.state.Agents)) {
			if agent == human || agent == reporter || !e.state.ExportLinkAgent(agent) {
				continue
			}
			a := e.state.Agents[agent]
			rows = append(rows, core.Result{"agent": a.ID, "name": a.Name})
		}
		return core.Result{"agents": rows}
	})
}
