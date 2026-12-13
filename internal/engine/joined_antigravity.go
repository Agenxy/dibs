// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"sort"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// JoinedAntigravityBindingPath is the scoped desktop verification endpoint.
const JoinedAntigravityBindingPath = "/api/antigravity-binding"

// JoinedAntigravityTarget describes the existing row a joined bridge may
// verify locally. It carries neither an agent token nor a desktop credential.
type JoinedAntigravityTarget struct {
	Host          string `json:"host"`
	Agent         string `json:"agent"`
	CreatedSerial uint64 `json:"created_serial"`
	Session       string `json:"session"`
	Workspace     string `json:"workspace"`
	Binding       uint64 `json:"binding"`
}

func joinedAntigravityTarget(l *core.Agent, host string) (JoinedAntigravityTarget, bool) {
	if l == nil || l.Retired() || l.Agent == nil || l.Agent.HostID != host || !antigravityHarness(l) ||
		hostedHeadlessly(l) || invitedAgent(l) || !core.LooksLikeThreadID(l.CurrentSession) ||
		cwdOf(l) == "" || l.AntigravityBindingSerial != 0 {
		return JoinedAntigravityTarget{}, false
	}
	return JoinedAntigravityTarget{
		Host: host, Agent: l.ID, CreatedSerial: l.CreatedSerial,
		Session: l.CurrentSession, Workspace: cwdOf(l), Binding: l.AntigravityBindingSerial,
	}, true
}

func (e *Engine) joinedAntigravityAttached(host string) bool {
	e.hostWakes.mu.Lock()
	defer e.hostWakes.mu.Unlock()
	b := e.hostWakes.bridges[host]
	return b != nil && b.antigravity
}

// JoinedAntigravityTargets projects only the authenticated host's existing,
// unbound Antigravity conversations. Paths in the projection are observations
// on that host and must be inspected there.
func (e *Engine) JoinedAntigravityTargets(ctx context.Context) ([]JoinedAntigravityTarget, error) {
	p, ok := HostPrincipalFrom(ctx)
	if !ok {
		return nil, ErrWakeFenceDenied
	}
	res, err := e.query(ctx, func() core.Result {
		if !e.joinedAntigravityAttached(p.HostID) {
			return core.Result{"error": ErrWakeFenceDenied}
		}
		targets := []JoinedAntigravityTarget{}
		for _, l := range e.state.Agents {
			if target, ok := joinedAntigravityTarget(l, p.HostID); ok {
				targets = append(targets, target)
			}
		}
		sort.Slice(targets, func(i, j int) bool { return targets[i].Agent < targets[j].Agent })
		return core.Result{"targets": targets}
	})
	if err != nil {
		return nil, err
	}
	targets, _ := res["targets"].([]JoinedAntigravityTarget)
	return targets, nil
}

// ConfirmJoinedAntigravity records an enrolled host's local observation. The
// writer checks the entire original target again, including its unbound state.
// It neither replaces a session nor changes the agent's host or workspace.
func (e *Engine) ConfirmJoinedAntigravity(ctx context.Context, observed JoinedAntigravityTarget) (bool, error) {
	p, ok := HostPrincipalFrom(ctx)
	if !ok || p.HostID != observed.Host {
		return false, ErrWakeFenceDenied
	}
	res, err := e.query(ctx, func() core.Result {
		if !e.joinedAntigravityAttached(p.HostID) {
			return core.Result{"error": ErrWakeFenceDenied}
		}
		l := e.state.Agents[observed.Agent]
		if l == nil || l.Agent == nil || l.Agent.HostID != p.HostID {
			return core.Result{"error": ErrWakeFenceDenied}
		}
		current, ok := joinedAntigravityTarget(l, p.HostID)
		if !ok || observed != current {
			return core.Result{"changed": false}
		}
		result, err := e.applyAndLedger(&core.Op{
			Kind: core.OpAntigravityBinding, AgentID: l.ID, SessionID: current.Session,
		}, time.Now())
		if err != nil {
			return core.Result{"error": err}
		}
		if result["changed"] == true && e.hasBlockingMail(l.ID) {
			e.retryWakeDecision(l.ID)
		}
		return result
	})
	return err == nil && res["changed"] == true, err
}
