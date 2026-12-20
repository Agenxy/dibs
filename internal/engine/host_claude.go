// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"crypto/rand"
	"log/slog"
	"slices"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

// ClaudeHostObservation describes a checked thread on its enrolled host.
// A missing app mapping is unknown. Cold requires a mapped app whose CLI
// and Desktop sidecars no longer identify a running process.
type ClaudeHostObservation struct {
	App     string                    `json:"app"`
	Cold    bool                      `json:"cold,omitempty"`
	Process harnessenv.SessionProcess `json:"process,omitzero"`
	Lineage []string                  `json:"lineage,omitempty"`
}

// MaxClaudeHostLineage fits a complete list of UUIDs in the host-result
// endpoint's 64 KiB envelope. An oversized list cannot authorize a rebind.
const MaxClaudeHostLineage = 1024

const (
	claudeHostProbeTTL = 20 * time.Second
	claudeHostFresh    = time.Minute
)

type claudeHostProbe struct {
	request    WakeRequest
	principal  core.HostPrincipal
	created    uint64
	activation uint64
	started    time.Time
}

type claudeHostEvidence struct {
	claudeHostProbe
	ClaudeHostObservation
	bridge        *hostBridge
	rebindRefusal string
}

func (e *Engine) joinedClaudeCandidate(l *core.Agent) bool {
	return l != nil && !l.Retired() && !invitedAgent(l) && !hostedHeadlessly(l) &&
		surfaceOf(l) == harnessenv.ClaudeDesktop && e.remoteHostOf(l) != "" &&
		core.LooksLikeThreadID(threadIDOf(l)) && !l.GuessedSession(threadIDOf(l))
}

func (e *Engine) claudeHostProbeCurrent(l *core.Agent, p claudeHostProbe) bool {
	return e.joinedClaudeCandidate(l) && e.remoteHostOf(l) == p.principal.HostID &&
		l.CreatedSerial == p.created && l.Activation == p.activation && threadIDOf(l) == p.request.Thread
}

// Writer only. A missing reply conveys no process or route evidence.
func (e *Engine) scanJoinedClaude(now time.Time) {
	hw := &e.hostWakes
	hw.mu.Lock()
	var timedOut []string
	for id, evidence := range e.claudeHostEvidence {
		if now.Sub(evidence.started) >= claudeHostFresh ||
			hw.bridges[evidence.principal.HostID] != evidence.bridge ||
			!e.claudeHostProbeCurrent(e.state.Agents[id], evidence.claudeHostProbe) {
			delete(e.claudeHostEvidence, id)
		}
	}
	var ids []string
	for host, b := range hw.bridges {
		if b.claudeObservation {
			probe := b.claudeProbe
			if probe.request.ID != 0 && now.Sub(probe.started) >= claudeHostProbeTTL {
				b.claudeProbe.request.ID = 0
				if e.claudeHostProbeCurrent(e.state.Agents[probe.request.Agent], probe) {
					e.rememberClaudeHostEvidence(claudeHostEvidence{claudeHostProbe: probe, bridge: b})
					timedOut = append(timedOut, probe.request.Agent)
				}
			}
			if ids == nil {
				ids = sortedAgentIDs(e.state)
			}
			e.nextClaudeHostProbe(host, b, ids, now)
		}
	}
	hw.mu.Unlock()
	for _, id := range timedOut {
		e.escalateContact(id)
	}
	if len(timedOut) != 0 {
		e.scanColdClaude()
	}
}

func (e *Engine) rememberClaudeHostEvidence(evidence claudeHostEvidence) {
	if e.claudeHostEvidence == nil {
		e.claudeHostEvidence = map[string]claudeHostEvidence{}
	}
	e.claudeHostEvidence[evidence.request.Agent] = evidence
}

func (e *Engine) nextClaudeHostProbe(host string, b *hostBridge, ids []string, now time.Time) {
	if b.claudeProbe.request.ID != 0 && now.Sub(b.claudeProbe.started) < claudeHostProbeTTL {
		return
	}
	credential := e.state.HostCredentials[host]
	p := core.HostPrincipal{HostID: host, Generation: credential.Generation}
	if !e.state.HostPrincipalActive(p) {
		return
	}
	// Resume after the previous id, so an unresponsive seat cannot starve
	// later candidates. Per host, only one request can be outstanding.
	start, found := slices.BinarySearch(ids, b.claudeProbe.request.Agent)
	if found {
		start++
	}
	for offset := range ids {
		id := ids[(start+offset)%len(ids)]
		l := e.state.Agents[id]
		if !e.joinedClaudeCandidate(l) || e.remoteHostOf(l) != host {
			continue
		}
		if obs := e.claudeHostEvidence[id]; obs.bridge == b && now.Sub(obs.started) < claudeHostProbeTTL {
			continue
		}
		check := claudeHostProbe{
			request: WakeRequest{
				ID: e.hostWakes.nextRequestIDLocked(), Host: host, Agent: id, Thread: threadIDOf(l),
				ClaudeObservation: rand.Text(), NoNavigation: true,
			},
			principal: p, created: l.CreatedSerial, activation: l.Activation, started: now,
		}
		select {
		case b.ch <- check.request:
			b.claudeProbe = check
			slog.Debug("joined Claude observation enqueued", "host", host, "request", check.request.ID)
		default:
		}
		return
	}
}

func (e *Engine) takeClaudeHostProbe(
	p core.HostPrincipal, r WakeResult, now time.Time,
) (*hostBridge, claudeHostProbe, bool) {
	hw := &e.hostWakes
	hw.mu.Lock()
	defer hw.mu.Unlock()
	b := hw.bridges[p.HostID]
	if b == nil || !b.claudeObservation {
		return nil, claudeHostProbe{}, false
	}
	check := b.claudeProbe
	if check.principal != p || check.request.ID != r.ID || check.request.ClaudeObservation != r.ClaudeObservation ||
		now.Sub(check.started) >= claudeHostProbeTTL {
		return nil, claudeHostProbe{}, false
	}
	b.claudeProbe.request.ID = 0
	return b, check, true
}

func (e *Engine) completeClaudeHostProbe(p core.HostPrincipal, r WakeResult) bool {
	now := time.Now()
	b, check, ok := e.takeClaudeHostProbe(p, r, now)
	if !ok {
		return false
	}
	l := e.state.Agents[check.request.Agent]
	obs := r.ClaudeHost
	if obs == nil || !validClaudeHostObservation(*obs) {
		e.scanJoinedClaude(now)
		return false
	}
	if !e.claudeHostProbeCurrent(l, check) {
		e.scanJoinedClaude(now)
		return true
	}
	var rebindRefusal string
	if obs.Process.PID > 1 {
		rebindRefusal = e.rebindJoinedClaude(l, *obs, p.HostID)
		if rebindRefusal != "" {
			obs.Process = harnessenv.SessionProcess{}
		}
		check.request.Thread = threadIDOf(l)
		check.activation = l.Activation
	}
	obs.Lineage = nil // the anchor list is only needed for the binding decision
	e.rememberClaudeHostEvidence(claudeHostEvidence{
		claudeHostProbe: check, ClaudeHostObservation: *obs, bridge: b, rebindRefusal: rebindRefusal,
	})
	e.scanColdClaude()
	if !obs.Cold && obs.Process.PID == 0 && e.hasBlockingMail(l.ID) {
		e.escalateContact(l.ID)
	}
	e.scanJoinedClaude(now)
	return true
}

func validClaudeHostObservation(obs ClaudeHostObservation) bool {
	if len(obs.Lineage) != 0 {
		if len(obs.Lineage) > MaxClaudeHostLineage || obs.Process.PID <= 1 ||
			!slices.Contains(obs.Lineage, obs.Process.Session) {
			return false
		}
		for _, thread := range obs.Lineage {
			if !core.LooksLikeThreadID(thread) {
				return false
			}
		}
	}
	if obs.App == "" {
		return !obs.Cold && obs.Process == (harnessenv.SessionProcess{})
	}
	if !harnessenv.IsClaudeAppSession(obs.App) {
		return false
	}
	if obs.Process == (harnessenv.SessionProcess{}) {
		return true
	}
	return !obs.Cold && obs.Process.PID > 1 && obs.Process.Start > 0 && core.LooksLikeThreadID(obs.Process.Session)
}

// VerifyJoinedClaudeRelay requires the bridge's live Desktop observation
// in addition to the agent token and an authenticated host.
func (e *Engine) VerifyJoinedClaudeRelay(ctx context.Context, token string) bool {
	p, scoped := HostPrincipalFrom(ctx)
	if !scoped || token == "" {
		return false
	}
	r, err := e.query(WithHostAgentToken(ctx, token), func() core.Result {
		obs, ok := e.joinedClaudeEvidence(e.state.AgentByToken(token))
		return core.Result{"verified": ok && obs.principal == p && obs.Process.PID > 1}
	})
	return err == nil && r["verified"] == true
}

func (e *Engine) joinedClaudeEvidence(l *core.Agent) (claudeHostEvidence, bool) {
	if !e.joinedClaudeCandidate(l) {
		return claudeHostEvidence{}, false
	}
	obs, ok := e.claudeHostEvidence[l.ID]
	if !ok || time.Since(obs.started) >= claudeHostFresh ||
		!e.claudeHostProbeCurrent(l, obs.claudeHostProbe) || !e.state.HostPrincipalActive(obs.principal) {
		return claudeHostEvidence{}, false
	}
	e.hostWakes.mu.Lock()
	current := e.hostWakes.bridges[obs.principal.HostID] == obs.bridge
	e.hostWakes.mu.Unlock()
	return obs, current
}

// A capable destination can establish a cold binding. Give its first
// observation a chance to reach the writer before offering generic contact.
func (e *Engine) handleJoinedClaudeMissingRoute(l *core.Agent) bool {
	if !e.joinedClaudeCandidate(l) {
		return false
	}
	if obs, ok := e.joinedClaudeEvidence(l); ok {
		if obs.Cold {
			e.relayPendingClaudeAsks(l, obs.App)
			e.scanColdClaude()
		}
		return obs.Cold || obs.Process.PID > 1
	}
	e.hostWakes.mu.Lock()
	bridge := e.hostWakes.bridges[e.remoteHostOf(l)]
	capable := bridge != nil && bridge.claudeObservation
	e.hostWakes.mu.Unlock()
	if capable {
		e.scanJoinedClaude(time.Now())
	}
	return capable
}

func (e *Engine) decorateJoinedWake(row map[string]any, l *core.Agent) {
	if e.remoteHostOf(l) == "" || invitedAgent(l) {
		return
	}
	view := core.Result{"self_wake": e.currentJoinedSelfWake(l)}
	if surfaceOf(l) == harnessenv.ClaudeDesktop {
		state := "unknown"
		if obs, ok := e.joinedClaudeEvidence(l); ok {
			switch {
			case obs.Cold:
				state = "cold"
			case obs.Process.PID > 1:
				state = "live"
			}
		}
		alert, contact := e.closedClaudeDelivery(l)
		view["claude_observation"] = state
		view["claude_relay_ready"] = e.liveClaudeRelay(l)
		view["claude_relay_available"] = contact && harnessenv.IsClaudeAppSession(alert.appSession) &&
			e.claudeRelayAvailable(l)
		view["claude_contact"] = contact
	}
	row["joined_wake"] = view
}

func (e *Engine) currentJoinedSelfWake(l *core.Agent) bool {
	own, session := e.SelfWaking(l.ID)
	return own && session != "" && l.SessionIsCurrent(session) && !l.GuessedSession(session)
}
