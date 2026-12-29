// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"crypto/subtle"
	"strconv"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// NativeSocketBridge is an off-writer, kernel-peer/native-parent observation.
// Only the MCP ingress supplies it; a metadata label alone is not evidence.
type NativeSocketBridge struct {
	Session string
	Process string
}

type (
	nativeSocketBridgeKey struct{}
	selfWakePeerKey       struct{}
)

// WithSelfWakePeer carries kernel peer identity for takeover invalidation only.
// It grants no native/companion capability.
func WithSelfWakePeer(ctx context.Context, peer string) context.Context {
	return context.WithValue(ctx, selfWakePeerKey{}, peer)
}

// WithNativeSocketBridge carries the independently verified local observation.
func WithNativeSocketBridge(ctx context.Context, bridge NativeSocketBridge) context.Context {
	return context.WithValue(ctx, nativeSocketBridgeKey{}, bridge)
}

type selfWakeBinding struct {
	agent, token, logical, physical, current, primary, bridge string
	created, generation                                       uint64
	confirmation                                              uint64
	claim                                                     string
	peer                                                      string
	release                                                   func()
	pending                                                   bool
	host                                                      string
	lifetime                                                  context.Context
	principal                                                 core.HostPrincipal
}

// RememberNativeMailbox records a successful native lifecycle's transport
// observation. It creates no suppression claim or durable session binding.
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
		row := e.nativeMailboxCandidate(token, logical, bridge)
		if row == nil {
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
			hold = selfWakeBinding{
				agent: row.ID, token: token, logical: logical, physical: bridge.Session,
				current: row.CurrentSession, primary: row.SessionID, bridge: bridge.Process,
				created: row.CreatedSerial, generation: row.CredentialGeneration,
			}
		}
		if !e.nativeHoldMatches(hold, row, bridge, logical) {
			return core.Result{"ok": false}
		}
		// A closing old subscription must not erase a newly confirmed renewal
		// while its replacement is still attaching. This is derived transport
		// state, not a credential or durable mailbox association.
		e.nextSelfWakeBinding++
		hold.confirmation = e.nextSelfWakeBinding
		e.nativeMailboxHolds[token] = hold
		return core.Result{"ok": true}
	})
}

// Writer-only admission. A retained alias alone cannot re-open a moved seat.
func (e *Engine) nativeMailboxCandidate(token, logical string, bridge NativeSocketBridge) *core.Agent {
	row := e.credentialAgent(token)
	if row == nil || row.Retired() || bridge.Session == "" || bridge.Process == "" ||
		logical == "" || !row.HoldsSession(logical) || row.Agent == nil || row.Agent.HostID != e.HostID() {
		return nil
	}
	current := row.CurrentSession
	if current == "" {
		current = row.SessionID
	}
	if current != logical && current != bridge.Session {
		return nil
	}
	return row
}

func (e *Engine) nativeHoldMatches(
	hold selfWakeBinding, row *core.Agent, bridge NativeSocketBridge, logical string,
) bool {
	return hold.logical == logical && hold.physical == bridge.Session && hold.bridge == bridge.Process &&
		hold.agent == row.ID && hold.created == row.CreatedSerial && hold.generation == row.CredentialGeneration &&
		hold.current == row.CurrentSession && hold.primary == row.SessionID &&
		row.Agent != nil && row.Agent.HostID == e.HostID()
}

func (e *Engine) admitSelfWakeBinding(
	ctx context.Context, token, session, claim, logical string,
) (*core.Agent, NativeSocketBridge, bool) {
	row := e.credentialAgent(token)
	bridge, _ := ctx.Value(nativeSocketBridgeKey{}).(NativeSocketBridge)
	if row == nil || row.Retired() {
		return nil, bridge, false
	}
	if logical == "" {
		peer, _ := ctx.Value(selfWakePeerKey{}).(string)
		owner := e.selfWakeOwnerFor(row, session)
		return row, bridge, row.SessionIsCurrent(session) && (owner == "" || peer == owner)
	}
	hold, confirmed := e.nativeMailboxHolds[token]
	if !confirmed || claim == "" || bridge.Session != session || bridge.Process == "" {
		return nil, bridge, false
	}
	return row, bridge, e.nativeHoldMatches(hold, row, bridge, logical)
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
		row, bridge, admitted := e.admitSelfWakeBinding(ctx, token, session, claim, logical)
		if !admitted {
			key = e.retainPendingSelfWake(ctx, row, token, session, claim, logical)
			return nil
		}
		if e.selfWakeBindings == nil {
			e.selfWakeBindings = map[string]selfWakeBinding{}
			e.selfWakeOwners = map[string]string{}
		}
		if logical != "" {
			e.selfWakeOwners[e.HostID()+"\x00"+session] = bridge.Process
			e.pruneSelfWakeBindings()
			// Pruning the final old route of this same bridge may have
			// removed its owner entry. This admitted replacement owns it now.
			e.selfWakeOwners[e.HostID()+"\x00"+session] = bridge.Process
		}
		e.nextSelfWakeBinding++
		key = strconv.FormatUint(e.nextSelfWakeBinding, 10)
		peer, _ := ctx.Value(selfWakePeerKey{}).(string)
		e.selfWakeBindings[key] = selfWakeBinding{
			agent: row.ID, token: token, logical: logical, physical: session,
			current: row.CurrentSession, primary: row.SessionID, bridge: bridge.Process,
			created: row.CreatedSerial, generation: row.CredentialGeneration, claim: claim,
			confirmation: e.nativeMailboxHolds[token].confirmation,
			peer:         peer,
			release:      e.AttachSelfWakerClaim(row.ID, session, claim),
		}
		accepted = true
		return nil
	})
	if err != nil || key == "" {
		release()
		return func() {}, false
	}
	return release, accepted
}

func (e *Engine) selfWakeIdentityCurrent(b selfWakeBinding) bool {
	// This is a retained observation, not a caller presenting a credential.
	// Counting it as contact lets unrelated board operations prevent recovery.
	row := e.state.Agents[b.agent]
	if row == nil || row.Retired() || b.token == "" ||
		subtle.ConstantTimeCompare([]byte(row.Token), []byte(b.token)) != 1 || row.CreatedSerial != b.created ||
		row.CredentialGeneration != b.generation {
		return false
	}
	return true
}

func (e *Engine) selfWakeCredentialCurrent(b selfWakeBinding) bool {
	if !e.selfWakeIdentityCurrent(b) {
		return false
	}
	row := e.state.Agents[b.agent]
	return row.CurrentSession == b.current && row.SessionID == b.primary
}

func (e *Engine) selfWakeBindingCurrent(b selfWakeBinding) bool {
	if !e.selfWakeCredentialCurrent(b) {
		return false
	}
	row := e.state.Agents[b.agent]
	if b.logical == "" {
		if owner := e.selfWakeOwnerFor(row, b.physical); owner != "" && b.peer != owner {
			return false
		}
		return row.SessionIsCurrent(b.physical)
	}
	return row.Agent != nil && row.Agent.HostID == e.HostID() && row.HoldsSession(b.logical) &&
		e.selfWakeOwners[e.HostID()+"\x00"+b.physical] == b.bridge
}

func (e *Engine) dropSelfWakeBinding(key string) {
	if b, ok := e.selfWakeBindings[key]; ok {
		delete(e.selfWakeBindings, key)
		b.release()
		if !b.pending {
			e.dropUnusedNativeHold(b)
		}
		if b.logical != "" {
			for _, other := range e.selfWakeBindings {
				if other.logical != "" && other.physical == b.physical && other.bridge == b.bridge {
					return
				}
			}
			owner := e.HostID() + "\x00" + b.physical
			if e.selfWakeOwners[owner] == b.bridge {
				delete(e.selfWakeOwners, owner)
			}
		}
	}
}

func (e *Engine) dropUnusedNativeHold(closing selfWakeBinding) {
	for _, b := range e.selfWakeBindings {
		if b.token == closing.token && !b.pending {
			return
		}
	}
	if hold, ok := e.nativeMailboxHolds[closing.token]; ok && hold.confirmation == closing.confirmation {
		delete(e.nativeMailboxHolds, closing.token)
	}
}

func (e *Engine) dropNamedSelfWakeBindings(agent, session, claim string) {
	for key, b := range e.selfWakeBindings {
		if b.agent == agent && b.claim == claim && b.physical == session {
			e.dropSelfWakeBinding(key)
		}
	}
}

func (e *Engine) pruneSelfWakeBindings() {
	for token, hold := range e.nativeMailboxHolds {
		if !e.selfWakeCredentialCurrent(hold) {
			delete(e.nativeMailboxHolds, token)
		}
	}
	for key, b := range e.selfWakeBindings {
		if b.pending {
			if !e.refreshPendingSelfWake(key, b) {
				e.dropSelfWakeBinding(key)
			}
			continue
		}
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

func (e *Engine) companionBeyondHook(row *core.Agent, session string) bool {
	if _, ok := e.companionFor(row, session); !ok {
		return false
	}
	primary := e.state.AgentForHookOn(session, "", e.HostID())
	return primary == nil || primary.ID != row.ID
}

// The busy-queue optimization assumes the next primary hook carries all new
// items. That is false for a companion mailbox: hooks deliberately stay
// primary-only. New companion items need their own bounded notice; exact
// socket-written keys still prevent repeating anything already quoted.
func (e *Engine) unqueuedCompanionCause(agents []*core.Agent, session string, now time.Time) bool {
	for _, row := range agents {
		if !e.companionBeyondHook(row, session) || !e.socketCanPresent(row, now) {
			continue
		}
		_, announcements := e.socketAnnouncements(row.ID, now)
		if len(e.unwrittenSocketKeys("mail:", e.wakeKeys(row.ID, now))) > 0 || len(announcements) > 0 ||
			len(e.unwrittenSocketKeys("notice:", e.dueNoticeKeys(row.ID))) > 0 {
			return true
		}
	}
	return false
}

// SelfWakeStanding is the subscription's own claim, not another bridge's route.
func (e *Engine) SelfWakeStanding(
	ctx context.Context, token, session, claim, logical string, selfWakes bool,
) (live, held bool) {
	_, _ = e.query(ctx, func() core.Result {
		e.pruneSelfWakeBindings()
		if !selfWakes {
			live, held = e.state.StreamStanding(token, session)
			return nil
		}
		bridge, _ := ctx.Value(nativeSocketBridgeKey{}).(NativeSocketBridge)
		peer, _ := ctx.Value(selfWakePeerKey{}).(string)
		for _, b := range e.selfWakeBindings {
			if b.token != token || b.physical != session || b.claim != claim || b.logical != logical {
				continue
			}
			live = e.selfWakeCredentialCurrent(b)
			if logical == "" {
				held = live && !b.pending && b.peer == peer
			} else {
				held = live && b.bridge == bridge.Process && bridge.Session == session
			}
			return nil
		}
		// Losing socket standing does not release the separately authenticated
		// inbox/recovery watch. Its own connection still has to close explicitly.
		live, _ = e.state.StreamStanding(token, session)
		return nil
	})
	return live, held
}
