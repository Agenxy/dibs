// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"errors"

	"github.com/agenxy/dibs/internal/core"
)

// ErrWakeFenceDenied deliberately distinguishes no foreign mailbox state.
var ErrWakeFenceDenied = errors.New("wake fence not available")

func lostHostWakeResult(id uint64, host, detail string, native bool) WakeResult {
	r := WakeResult{ID: id, Host: host, Detail: detail}
	if native {
		r.NoRetry, r.NativeDelivery = true, "unknown"
	}
	return r
}

// HostWakeOwed is a read-only pre-write fence for a native host bridge. It
// neither consumes mail nor confirms delivery. The request must still await
// admission or hold an app-open lease for its original host, binding and mail.
func (e *Engine) HostWakeOwed(ctx context.Context, id uint64, host string) (bool, error) {
	principal, _ := HostPrincipalFrom(ctx)
	res, err := e.query(ctx, func() core.Result {
		if known, owed := e.joinedQueueOpenOwed(principal, host, id); known {
			return core.Result{"owed": owed}
		}
		e.hostWakes.mu.Lock()
		p, found := e.hostWakes.pending[id]
		bridge := e.hostWakes.bridges[host]
		e.hostWakes.mu.Unlock()
		if !found || p.host != host || p.codexCheck != "" ||
			(p.plan.request.AntigravityBinding != 0 && principal.HostID != host) {
			return core.Result{"denied": true}
		}
		bindingFenced := p.plan.request.AntigravityBinding != 0 || p.plan.request.TrackQueueOpen
		if bindingFenced && (bridge != p.bridge || !e.remotePlanCurrent(e.state.Agents[p.plan.agent], p.plan)) {
			return core.Result{"owed": false}
		}
		return core.Result{"owed": e.originalNativeWakeOwed(p.plan, p.plan.agent)}
	})
	if res["denied"] == true {
		return false, ErrWakeFenceDenied
	}
	owed, _ := res["owed"].(bool)
	return owed, err
}
