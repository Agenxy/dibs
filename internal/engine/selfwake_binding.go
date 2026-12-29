// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"strconv"

	"github.com/agenxy/dibs/internal/core"
)

// NativeSocketBridge is an off-writer, kernel-peer/native-parent observation.
// Only the MCP ingress supplies it; a metadata label alone is not evidence.
type NativeSocketBridge struct {
	Session string
	Process string
}

type nativeSocketBridgeKey struct{}

// WithNativeSocketBridge carries the independently verified local observation.
func WithNativeSocketBridge(ctx context.Context, bridge NativeSocketBridge) context.Context {
	return context.WithValue(ctx, nativeSocketBridgeKey{}, bridge)
}

type selfWakeBinding struct {
	agent, token, logical, physical, current, primary, bridge string
	created, generation                                       uint64
	claim                                                     string
	release                                                   func()
}

// ConfirmNativeMailbox is the private, authenticated control path. The bridge
// invokes it only for a completed lifecycle whose native hook principal it
// verified. The daemon separately verifies the local peer/parent observation.
func (e *Engine) RememberNativeMailbox(ctx context.Context, token string) {
	_, _ = e.query(ctx, func() core.Result {
		bridge, _ := ctx.Value(nativeSocketBridgeKey{}).(NativeSocketBridge)
		row := e.credentialAgent(token)
		if row == nil || row.Retired() || bridge.Session == "" || bridge.Process == "" ||
			row.Agent == nil || row.Agent.HostID != e.HostID() {
			return nil
		}
		logical := row.CurrentSession
		if logical == "" {
			logical = row.SessionID
		}
		if logical == "" {
			return nil
		}
		if e.nativeMailboxHolds == nil {
			e.nativeMailboxHolds = map[string]selfWakeBinding{}
		}
		e.nativeMailboxHolds[token] = selfWakeBinding{
			agent: row.ID, token: token, logical: logical, physical: bridge.Session,
			current: row.CurrentSession, primary: row.SessionID, bridge: bridge.Process,
			created: row.CreatedSerial, generation: row.CredentialGeneration,
		}
		return nil
	})
}

// ConfirmNativeMailbox rechecks the successful lifecycle observation; a
// subscription assertion cannot manufacture a hold for another bridge.
func (e *Engine) ConfirmNativeMailbox(ctx context.Context, token, logical string) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		bridge, _ := ctx.Value(nativeSocketBridgeKey{}).(NativeSocketBridge)
		row := e.credentialAgent(token)
		if row == nil || row.Retired() || bridge.Session == "" || bridge.Process == "" ||
			logical == "" || !row.HoldsSession(logical) || row.Agent == nil || row.Agent.HostID != e.HostID() {
			return core.Result{"ok": false}
		}
		// A retained alias must not re-open a route after the seat moved.
		current := row.CurrentSession
		if current == "" {
			current = row.SessionID
		}
		if current != logical && current != bridge.Session {
			return core.Result{"ok": false}
		}
		hold, ok := e.nativeMailboxHolds[token]
		if !ok {
			// A live qualified managed bridge re-attests over the private
			// control path after a daemon restart. The ingress verified its
			// current board's native lane and kernel peer; subscriptions never
			// enter here and cannot create this observation.
			if e.nativeMailboxHolds == nil {
				e.nativeMailboxHolds = map[string]selfWakeBinding{}
			}
			hold = selfWakeBinding{agent: row.ID, token: token, logical: logical, physical: bridge.Session,
				current: row.CurrentSession, primary: row.SessionID, bridge: bridge.Process,
				created: row.CreatedSerial, generation: row.CredentialGeneration}
			e.nativeMailboxHolds[token] = hold
			ok = true
		}
		return core.Result{"ok": ok && hold.logical == logical && hold.physical == bridge.Session &&
			hold.bridge == bridge.Process && hold.created == row.CreatedSerial &&
			hold.generation == row.CredentialGeneration && hold.current == row.CurrentSession && hold.primary == row.SessionID}
	})
}

// AttachSelfWakerFor validates the standing before suppressing daemon delivery.
// A native companion is a live transport association, never a core binding.
func (e *Engine) AttachSelfWakerFor(ctx context.Context, token, session, claim, logical string) (func(), bool) {
	var key string
	accepted := false
	release := func() {
		_, _ = e.query(context.Background(), func() core.Result {
			e.dropSelfWakeBinding(key)
			return nil
		})
	}
	_, err := e.query(ctx, func() core.Result {
		e.pruneSelfWakeBindings()
		row := e.credentialAgent(token)
		if row == nil || row.Retired() {
			return nil
		}
		bridge, _ := ctx.Value(nativeSocketBridgeKey{}).(NativeSocketBridge)
		if logical != "" {
			hold, confirmed := e.nativeMailboxHolds[token]
			if claim == "" || bridge.Session != session || bridge.Process == "" ||
				!confirmed || hold.logical != logical || hold.bridge != bridge.Process || hold.physical != session ||
				hold.created != row.CreatedSerial || hold.generation != row.CredentialGeneration ||
				hold.current != row.CurrentSession || hold.primary != row.SessionID {
				return nil
			}
		} else if !row.SessionIsCurrent(session) {
			return nil
		}
		if e.selfWakeBindings == nil {
			e.selfWakeBindings = map[string]selfWakeBinding{}
			e.selfWakeOwners = map[string]string{}
		}
		if logical != "" {
			e.selfWakeOwners[e.HostID()+"\x00"+session] = bridge.Process
			e.pruneSelfWakeBindings()
		}
		e.nextSelfWakeBinding++
		key = strconv.FormatUint(e.nextSelfWakeBinding, 10)
		e.selfWakeBindings[key] = selfWakeBinding{
			agent: row.ID, token: token, logical: logical, physical: session,
			current: row.CurrentSession, primary: row.SessionID, bridge: bridge.Process,
			created: row.CreatedSerial, generation: row.CredentialGeneration, claim: claim,
			release: e.AttachSelfWakerClaim(row.ID, session, claim),
		}
		accepted = true
		return nil
	})
	if err != nil || !accepted {
		release()
		return func() {}, false
	}
	return release, true
}

func (e *Engine) selfWakeCredentialCurrent(b selfWakeBinding) bool {
	row := e.credentialAgent(b.token)
	if row == nil || row.Retired() || row.ID != b.agent || row.CreatedSerial != b.created ||
		row.CredentialGeneration != b.generation || row.CurrentSession != b.current || row.SessionID != b.primary {
		return false
	}
	return true
}

func (e *Engine) selfWakeBindingCurrent(b selfWakeBinding) bool {
	if !e.selfWakeCredentialCurrent(b) {
		return false
	}
	row := e.credentialAgent(b.token)
	if b.logical == "" {
		return row.SessionIsCurrent(b.physical)
	}
	return row.Agent != nil && row.Agent.HostID == e.HostID() && row.HoldsSession(b.logical) &&
		e.selfWakeOwners[e.HostID()+"\x00"+b.physical] == b.bridge
}

func (e *Engine) dropSelfWakeBinding(key string) {
	if b, ok := e.selfWakeBindings[key]; ok {
		delete(e.selfWakeBindings, key)
		b.release()
	}
}

func (e *Engine) pruneSelfWakeBindings() {
	for token, hold := range e.nativeMailboxHolds {
		if !e.selfWakeCredentialCurrent(hold) {
			delete(e.nativeMailboxHolds, token)
		}
	}
	for key, b := range e.selfWakeBindings {
		if !e.selfWakeBindingCurrent(b) {
			e.dropSelfWakeBinding(key)
		}
	}
}

func (e *Engine) companionFor(row *core.Agent, session string) (selfWakeBinding, bool) {
	for _, b := range e.selfWakeBindings {
		if b.agent == row.ID && b.logical != "" && b.physical == session && e.selfWakeBindingCurrent(b) {
			return b, true
		}
	}
	return selfWakeBinding{}, false
}

func (e *Engine) socketSessionKey(row *core.Agent) string {
	for _, b := range e.selfWakeBindings {
		if b.agent == row.ID && b.logical != "" && e.selfWakeBindingCurrent(b) {
			return e.HostID() + "\x00" + b.physical
		}
	}
	return socketSessionKey(row)
}

func (e *Engine) socketSessionCurrent(ctx context.Context, row *core.Agent, session string) bool {
	if row.SessionIsCurrent(session) {
		return true
	}
	b, ok := e.companionFor(row, session)
	bridge, _ := ctx.Value(nativeSocketBridgeKey{}).(NativeSocketBridge)
	return ok && bridge.Session == session && bridge.Process == b.bridge
}

func (e *Engine) socketSessionHeld(row *core.Agent, session string) bool {
	if row.SessionIsCurrent(session) {
		return true
	}
	_, ok := e.companionFor(row, session)
	return ok
}

// SelfWakeStanding is the subscription's own claim, not another bridge's route.
func (e *Engine) SelfWakeStanding(ctx context.Context, token, session, claim, logical string) (live, held bool) {
	_, _ = e.query(ctx, func() core.Result {
		e.pruneSelfWakeBindings()
		live, held = e.state.StreamStanding(token, session)
		if logical == "" || !live {
			return nil
		}
		held = false
		row := e.credentialAgent(token)
		bridge, _ := ctx.Value(nativeSocketBridgeKey{}).(NativeSocketBridge)
		for _, b := range e.selfWakeBindings {
			if b.agent == row.ID && b.token == token && b.physical == session && b.claim == claim &&
				b.logical == logical && b.bridge == bridge.Process && bridge.Session == session {
				held = true
			}
		}
		return nil
	})
	return live, held
}
