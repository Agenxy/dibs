// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"log/slog"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

// A relay must be able to receive the ordinary Dibs notify in its own live
// Claude Desktop session. PID birth evidence prevents treating a recycled PID
// as the opted-in session.
func (e *Engine) liveClaudeRelay(l *core.Agent) bool {
	if !claudeRelayOptedIn(l) {
		return false
	}
	if e.ownsHost(l) {
		return l.Status == core.StatusActive && e.sameProcess(l) &&
			(e.contactLooksLive(l) || e.socketOwnsDelivery(l) || e.hasWakeRoute(l))
	}
	obs, ok := e.joinedClaudeEvidence(l)
	return ok && obs.Process.PID > 1 && (e.currentJoinedSelfWake(l) || e.hasWakeRoute(l))
}

func claudeRelayOptedIn(l *core.Agent) bool {
	return !l.Retired() && surfaceOf(l) == harnessenv.ClaudeDesktop && l.Agent.ClaudeRelay == core.ClaudeRelayEnabled
}

func (e *Engine) activeClaudeRelay(l *core.Agent) *core.ClaudeRelayEpisode {
	episode := e.state.ActiveClaudeRelay(l)
	if episode != nil {
		relay := e.state.Agents[episode.RelayAgent]
		if e.sameContactHost(l, relay) && e.liveClaudeRelay(relay) && relay.CreatedSerial == episode.RelayCreated {
			return episode
		}
	}
	return nil
}

func (e *Engine) offerClaudeRelay(l *core.Agent, m *core.Message, app string) *core.ClaudeRelayEpisode {
	if !e.claudeRelayableAsk(l, m, app) {
		return nil
	}
	if e.state.ActiveClaudeRelay(l) != nil {
		// A lapsed assignment can fall back to human contact. It cannot cause
		// a second relay notice for the same episode.
		return e.activeClaudeRelay(l)
	}
	for _, id := range sortedAgentIDs(e.state) {
		relay := e.state.Agents[id]
		if id == m.From || !e.eligibleClaudeRelay(l, relay) {
			continue
		}
		if e.sendClaudeRelayNotice(m, id, app) {
			return l.ClaudeRelay
		}
	}
	return nil
}

func (e *Engine) claudeRelayableAsk(l *core.Agent, m *core.Message, app string) bool {
	return m.RelayableClaudeAsk() && !m.ClaudeRelayOffered && harnessenv.IsClaudeAppSession(app) &&
		m.To == l.ID && m.From != m.To && e.socketActionableMessage(m)
}

func (e *Engine) claudeRelayOptInHint(target *core.Agent, m *core.Message, app string, senderCanRelay bool) string {
	if senderCanRelay || !e.claudeRelayableAsk(target, m, app) {
		return ""
	}
	for _, seat := range e.state.Agents {
		if seat != target && claudeRelayOptedIn(seat) && e.sameContactHost(target, seat) {
			return ""
		}
	}
	return " No other Claude Desktop seat on the recipient's host has opted in to relay. " +
		"Call update(claude_relay:true) from a live Claude Desktop session on that host."
}

func (e *Engine) eligibleClaudeRelay(target, relay *core.Agent) bool {
	return target != relay && e.sameContactHost(target, relay) && e.liveClaudeRelay(relay)
}

// claudeRelayAvailable is a read-only route check for a cold target. The
// sender of an actual ask is additionally excluded at assignment time.
func (e *Engine) claudeRelayAvailable(target *core.Agent) bool {
	if e.WakePolicy() == WakeNone {
		return false
	}
	if e.state.ActiveClaudeRelay(target) != nil {
		return e.activeClaudeRelay(target) != nil
	}
	for _, relay := range e.state.Agents {
		if e.eligibleClaudeRelay(target, relay) {
			return true
		}
	}
	return false
}

func (e *Engine) sameContactHost(target, relay *core.Agent) bool {
	return !target.Retired() && !relay.Retired() &&
		e.ownsHost(target) == e.ownsHost(relay) && e.remoteHostOf(target) == e.remoteHostOf(relay)
}

func (e *Engine) sendClaudeRelayNotice(m *core.Message, relay, app string) bool {
	now := time.Now()
	reporter := e.state.Agents[e.dibsRowLocked()]
	if reporter == nil || reporter.Token == "" || reporter.Status != core.StatusActive {
		res, err := e.exec(dibsRegistration(), now)
		_, token, err := dibsRegistrationResult(res, err)
		if err != nil {
			return false
		}
		reporter = e.credentialAgent(token)
	}
	op := &core.Op{
		Kind: core.OpClaudeRelayNotified, Token: reporter.Token, AgentID: reporter.ID,
		MsgSerial: m.Serial, To: relay, SessionID: app, MsgType: core.MsgNotify,
		SessionAlias: threadIDOf(e.state.Agents[m.To]),
		Body:         core.ClaudeRelayNotice(m), MailboxCapacity: true, MailboxUnreadOnly: true, ContactOnce: true,
	}
	if host := e.remoteHostOf(e.state.Agents[m.To]); host != "" {
		op.Agent = &core.AgentInfo{HostID: host}
	}
	if err := e.state.Admit(op); err != nil {
		return false
	}
	_, err := e.applyAndLedger(op, now)
	if err != nil {
		slog.Warn("could not save a Claude Desktop relay notice", "relay", relay, "err", err)
	}
	return err == nil
}

func (e *Engine) relayPendingClaudeAsks(l *core.Agent, app string) {
	if !harnessenv.IsClaudeAppSession(app) || e.state.ActiveClaudeRelay(l) != nil {
		return
	}
	for _, m := range e.state.Inbox(l.ID) {
		if e.offerClaudeRelay(l, m, app) != nil {
			return
		}
	}
}

func (e *Engine) closeClaudeRelayOnTurn(l *core.Agent, now time.Time) {
	if episode := e.state.ActiveClaudeRelay(l); episode != nil {
		op := &core.Op{Kind: core.OpClaudeRelayResolved, AgentID: l.ID, ContactSerial: episode.NoticeSerial}
		if e.state.Admit(op) == nil {
			if _, err := e.applyAndLedger(op, now); err != nil {
				slog.Warn("could not close a Claude Desktop relay episode", "agent", l.ID, "err", err)
			}
		}
	}
}

func addClaudeRelayAssignment(result core.Result, episode *core.ClaudeRelayEpisode) {
	result["relay_agent"] = episode.RelayAgent
	result["relay_notice_serial"] = episode.NoticeSerial
	result["relay_source_serial"] = episode.SourceSerial
}

// Present an actionable session only while the notice still belongs to the
// same opt-in seat and the target has not resumed or read the original ask.
func (e *Engine) visibleClaudeRelaySession(m *core.Message) string {
	if m.ClaudeRelaySession == "" {
		return ""
	}
	relay := e.state.Agents[m.To]
	if surfaceOf(relay) != harnessenv.ClaudeDesktop ||
		relay.Agent.ClaudeRelay != core.ClaudeRelayEnabled {
		return ""
	}
	for _, target := range e.state.Agents {
		if episode := e.state.ActiveClaudeRelay(target); episode != nil &&
			episode.NoticeSerial == m.Serial && episode.RelayAgent == m.To && episode.RelayCreated == relay.CreatedSerial &&
			e.sameContactHost(target, relay) && e.coldClaudeAppCurrent(target, m.ClaudeRelaySession) {
			return m.ClaudeRelaySession
		}
	}
	return ""
}

// A cold seat can be observed before its relay has been checked. Hold the
// grouped alert while a same-host opted-in candidate with an actual route
// awaits its first observation. An unknown result or timeout ends the wait.
func (e *Engine) waitingForJoinedClaudeRelay(target *core.Agent) bool {
	if e.remoteHostOf(target) == "" || e.state.ActiveClaudeRelay(target) != nil {
		return false
	}
	for _, l := range e.state.Agents {
		if l == target || !e.sameContactHost(target, l) || !e.joinedClaudeCandidate(l) ||
			l.Agent.ClaudeRelay != core.ClaudeRelayEnabled {
			continue
		}
		// During rebind an attached claim can name the next CLI id. This
		// defers human contact until the observation, but cannot route a wake.
		self, _ := e.SelfWaking(l.ID)
		if !self && !e.hasWakeRoute(l) && !e.pendingJoinedSelfWake(l) {
			continue
		}
		if _, known := e.joinedClaudeEvidence(l); !known {
			return true
		}
	}
	return false
}
