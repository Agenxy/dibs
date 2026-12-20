// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// The destination bridge is the first reader that can observe these rollouts
// after a hub restart. Scan once per attachment, without submitting app input.
func (e *Engine) startJoinedCodexTurnRecovery(host string, bridge *hostBridge) {
	if !bridge.codexStartup {
		return
	}
	credential := e.state.HostCredentials[host]
	principal := core.HostPrincipal{HostID: host, Generation: credential.Generation}
	if !e.state.HostPrincipalActive(principal) {
		return
	}
	var bindings []codexStartupBinding
	for _, id := range sortedAgentIDs(e.state) {
		l := e.state.Agents[id]
		if codexStartupCandidate(l) && e.remoteHostOf(l) == host {
			bindings = append(bindings, startupCodexBinding(l, host))
		}
	}
	if len(bindings) == 0 {
		return
	}
	ctx := e.deliveryContext()
	finish := e.startWakeWorker("", "joined-codex-startup-observation")
	go func() {
		defer finish()
		for _, binding := range bindings {
			if ctx.Err() != nil {
				return
			}
			e.recoverJoinedCodexBinding(ctx, principal, bridge, binding)
		}
	}()
}

func (e *Engine) recoverJoinedCodexBinding(
	ctx context.Context, principal core.HostPrincipal, bridge *hostBridge, binding codexStartupBinding,
) {
	r, err := e.query(ctx, func() core.Result {
		l := e.state.Agents[binding.agent]
		if !e.state.HostPrincipalActive(principal) || !e.codexStartupBindingCurrent(binding, l) {
			return nil
		}
		return e.enqueueCodexHostCheck(binding.agent, binding.host, binding.thread, bridge, CodexHostCheck{Startup: true})
	})
	if err != nil || r == nil {
		return
	}
	observation := e.waitCodexHostCheck(ctx, r)
	if observation == nil || observation.Startup == nil || observation.Startup.Outcome == "" {
		return
	}
	_, _ = e.query(ctx, func() core.Result {
		e.hostWakes.mu.Lock()
		current := e.hostWakes.bridges[binding.host] == bridge
		e.hostWakes.mu.Unlock()
		if current && e.state.HostPrincipalActive(principal) {
			e.recoverCodexTurn(binding, observation.Startup, time.Now())
		}
		return nil
	})
}
