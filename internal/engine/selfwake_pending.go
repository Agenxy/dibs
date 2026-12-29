// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"strconv"

	"github.com/agenxy/dibs/internal/core"
)

// A joined app can open its authenticated stream before its host observation
// rebinds the seat. Retain the assertion, never suppression or mailbox standing.
// A native companion still needs its separate successful confirmation.
func (e *Engine) retainPendingSelfWake(
	ctx context.Context, row *core.Agent, token, session, claim, logical string,
) string {
	if row == nil || logical != "" || session == "" || claim == "" || row.SessionIsCurrent(session) {
		return ""
	}
	peer, _ := ctx.Value(selfWakePeerKey{}).(string)
	if owner := e.selfWakeOwnerFor(row, session); owner != "" && owner != peer {
		return ""
	}
	if e.selfWakeBindings == nil {
		e.selfWakeBindings = map[string]selfWakeBinding{}
		e.selfWakeOwners = map[string]string{}
	}
	e.nextSelfWakeBinding++
	key := strconv.FormatUint(e.nextSelfWakeBinding, 10)
	principal, _ := HostPrincipalFrom(ctx)
	host := ""
	if row.Agent != nil {
		host = row.Agent.HostID
	}
	e.selfWakeBindings[key] = selfWakeBinding{
		agent: row.ID, token: token, physical: session, claim: claim,
		created: row.CreatedSerial, generation: row.CredentialGeneration,
		current: row.CurrentSession, primary: row.SessionID,
		peer: peer, host: host, lifetime: ctx, principal: principal, pending: true,
		release: func() {},
	}
	return key
}

// Writer-only, at the recorded binding event as well as ordinary pruning. No
// timer and no passive credential contact: only the exact retained stream can
// activate, before that event's relay/fallback decision is projected.
func (e *Engine) refreshPendingSelfWake(key string, b selfWakeBinding) bool {
	if !e.selfWakeIdentityCurrent(b) || b.lifetime.Err() != nil ||
		(b.principal.HostID != "" && !e.state.HostPrincipalActive(b.principal)) {
		return false
	}
	row := e.state.Agents[b.agent]
	host := ""
	if row.Agent != nil {
		host = row.Agent.HostID
	}
	if host != b.host {
		return false
	}
	if owner := e.selfWakeOwnerFor(row, b.physical); owner != "" && owner != b.peer {
		return false // a newer native owner cannot be displaced by this old assertion
	}
	if !row.SessionIsCurrent(b.physical) {
		return row.CurrentSession == b.current && row.SessionID == b.primary
	}
	b.pending = false
	b.current, b.primary = row.CurrentSession, row.SessionID
	b.release = e.AttachSelfWakerClaim(b.agent, b.physical, b.claim)
	e.selfWakeBindings[key] = b
	return true
}

func (e *Engine) selfWakeOwnerFor(row *core.Agent, session string) string {
	host := e.HostID()
	if row.Agent != nil && row.Agent.HostID != "" {
		host = row.Agent.HostID
	}
	return e.selfWakeOwners[host+"\x00"+session]
}

// A pending assertion is not delivery. It can only defer the existing first
// host-observation decision while a capable host bridge is connected. Its
// normal observation response (including unknown) or probe timeout ends that
// wait; losing the host bridge cannot park human contact indefinitely.
func (e *Engine) pendingJoinedSelfWake(row *core.Agent) bool {
	e.pruneSelfWakeBindings()
	e.hostWakes.mu.Lock()
	bridge := e.hostWakes.bridges[e.remoteHostOf(row)]
	capable := bridge != nil && bridge.claudeObservation
	e.hostWakes.mu.Unlock()
	if !capable {
		return false
	}
	for _, b := range e.selfWakeBindings {
		if b.pending && b.agent == row.ID {
			return true
		}
	}
	return false
}
