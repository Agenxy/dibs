// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"fmt"
	"strings"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

// A startup observation can establish the route failure before a per-message
// wake probe has run. Confirm that the recorded seat still has no route.
func (e *Engine) closedClaudeDelivery(l *core.Agent) (appBindingAlert, bool) {
	if l.Retired() || surfaceOf(l) != harnessenv.ClaudeDesktop ||
		e.hasWakeRoute(l) || e.socketOwnsDelivery(l) {
		return appBindingAlert{}, false
	}
	if !e.ownsHost(l) {
		return e.closedClaudeBinding(l)
	}
	if seen, _ := e.seenEvidence(l, false); e.contactLooksLiveAt(l, seen) {
		return appBindingAlert{}, false
	}
	if alert, ok := e.closedClaudeBinding(l); ok {
		return alert, true
	}
	if l.PID > 1 && e.sameProcess(l) {
		return appBindingAlert{}, false
	}
	if seat, ok := e.state.ColdClaudeContact.Seat(l, threadIDOf(l)); ok {
		return appBindingAlert{appSession: seat.AppSession}, true
	}
	return appBindingAlert{}, false
}

func (e *Engine) addClosedClaudeSendResult(l *core.Agent, m *core.Message, res core.Result) bool {
	if m == nil || l == nil || m.To != l.ID {
		return false
	}
	alert, ok := e.closedClaudeDelivery(l)
	if !ok {
		return false
	}
	delivery := core.Result{"woken": false, "reason": "claude_desktop_no_background_route"}
	if harnessenv.IsClaudeAppSession(alert.appSession) {
		delivery["session"] = alert.appSession
	}
	projects := e.unreachableClaudeProjects(l)
	note := e.closedClaudeSendNote(l, m, alert)
	if len(projects) != 0 {
		delivery["unreachable_projects"] = projects
		note += " No reachable seat in " + strings.Join(projects, ", ") + "."
	}
	res["delivery"], res["note"] = delivery, note
	if res["deduplicated"] == true {
		if episode := e.activeClaudeRelay(l); episode != nil {
			addClaudeRelayAssignment(delivery, episode)
		}
		return true
	}
	if episode := e.offerClaudeRelay(l, m, alert.appSession); episode != nil {
		addClaudeRelayAssignment(delivery, episode)
		res["note"] = note + " Relay notice stored for " + episode.RelayAgent + "."
		return true
	}
	e.addClaudeSenderRelay(delivery, m, alert.appSession)
	res["note"] = note + e.claudeRelayOptInHint(l, m, alert.appSession, delivery["relay"] != nil)
	e.postColdClaudeAsk(l.ID, m, projects)
	if !e.ownsHost(l) && !e.coveredByColdClaude(l.ID) {
		e.scanColdClaude()
	}
	return true
}

// The app owns the input call. The board offers only a factual notice for a
// sender in that same local app environment, under the ordinary wake policy.
func (e *Engine) addClaudeSenderRelay(delivery core.Result, m *core.Message, session string) {
	sender := e.state.Agents[m.From]
	if sender.Retired() || surfaceOf(sender) != harnessenv.ClaudeDesktop ||
		!e.sameContactHost(e.state.Agents[m.To], sender) ||
		m.From == m.To || !harnessenv.IsClaudeAppSession(session) || !e.socketActionableMessage(m) ||
		m.Consumed || e.messagePresented(m.To, m) {
		return
	}
	delivery["relay"] = core.Result{
		"session": session,
		"notice":  core.ClaudeRelayNotice(m),
	}
}

func (e *Engine) closedClaudeBinding(l *core.Agent) (appBindingAlert, bool) {
	if !e.ownsHost(l) {
		obs, ok := e.joinedClaudeEvidence(l)
		return appBindingAlert{appSession: obs.App, thread: threadIDOf(l)},
			ok && obs.Cold && !e.lastEvidenceOf(l).After(obs.started)
	}
	alert := e.appBindings[l.ID]
	return alert, alert.reason == "waiting-thread-open" && alert.created == l.CreatedSerial &&
		alert.thread == threadIDOf(l) && alert.surface == surfaceOf(l) &&
		!e.lastEvidenceOf(l).After(alert.evidence)
}

// Contact resolution follows a read, withdrawal, or diagnosed binding change.
func (e *Engine) closedClaudeContactEpisode(l *core.Agent) uint64 {
	var serial uint64
	for id, c := range e.state.Contacts {
		if c.Recipient == l.ID && c.Reason == core.ContactClaudeUnavailable &&
			c.ResolvedAt.IsZero() && id >= l.CreatedSerial {
			serial = max(serial, id)
		}
	}
	return serial
}

func noSessionSendNote(l *core.Agent) string {
	return "Stored in " + l.ID + "'s mailbox. It has no reachable session. " +
		"Delivery is pull-only until the recipient checks in or opens its inbox. For a reply, send to another agent."
}

func (e *Engine) closedClaudeSendNote(l *core.Agent, m *core.Message, alert appBindingAlert) string {
	note := "Stored in " + l.ID + "'s mailbox. Claude Desktop has no available background input route. " +
		"A started turn and a mail read are unconfirmed."
	if argv := harnessenv.ClaudeOpenArgv(alert.appSession); len(argv) != 0 {
		note += " Claude Desktop session " + alert.appSession + ": " + argv[len(argv)-1] + "."
	}
	if e.coveredByColdClaude(l.ID) {
		return note + fmt.Sprintf(" The board lists this seat in grouped contact alert #%d.",
			e.state.ColdClaudeContact.Serial)
	}
	if c := e.state.Contacts[m.ContactEscalatedAt]; c != nil {
		switch e.contactPostingState(c) {
		case "posted":
			if c.OldestSerial == m.Serial {
				note += fmt.Sprintf(" Contact alert #%d was posted for the person.", c.Serial)
			} else {
				note += fmt.Sprintf(" Your mail joined contact alert #%d, which was posted for the person.", c.Serial)
			}
		case "failed":
			note += fmt.Sprintf(" Contact alert #%d was recorded; notification posting failed.", c.Serial)
		case "resolved":
			note += fmt.Sprintf(" Contact alert #%d is resolved.", c.Serial)
		default:
			note += fmt.Sprintf(" Contact alert #%d was recorded for the person; notification posting is unconfirmed.", c.Serial)
		}
	}
	return note
}

// Absence of a route or a dormant status alone proves no harness closure. Use
// the same positive process evidence the board's proc_alive projection uses.
func (e *Engine) closedHarnessNote(l *core.Agent, socket bool) string {
	if socket || l.PID <= 1 || e.prober == nil || !e.ownsHost(l) ||
		e.prober.Alive(l.PID) || e.sessionMovedProcess(l) ||
		e.processContact[l.ID] == recordedProcess(l) {
		return ""
	}
	if e.noSessionToOpen(l) {
		return "The recorded harness closed. " + noSessionSendNote(l)
	}
	note := "Stored in " + l.ID + "'s mailbox; harness closed. No started turn or read mail is confirmed. " +
		"The mail waits for the original harness to start or a supported background wake to reach it. " +
		"An unanswered question or request can expire. " +
		"For time-sensitive work, choose another agent with a reachable harness."
	if surfaceOf(l) == harnessenv.ClaudeDesktop {
		note += " The Claude Desktop session and contact alert status are reported after the background route check."
	} else {
		note += " Unconfirmed delivery may raise a contact alert to the person."
		if thread := threadIDOf(l); thread != "" {
			note += " Original session: " + thread + "."
		}
	}
	if l.Status == core.StatusArchived {
		note += " Retention has ARCHIVED its row; it must register with the same nonce to recover its mailbox."
	}
	return note
}
