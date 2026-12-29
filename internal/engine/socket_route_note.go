// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

// A socket's existence says where a wake could go, not whether this mail
// buys one. Classify the actual recorded message by the writer's shared rule.
func (e *Engine) sendDeliveryNote(l *core.Agent, m *core.Message) string {
	if l == nil {
		return ""
	}
	if l.Retired() || e.isTheHuman(l.ID) || m == nil || m.To != l.ID {
		return e.PullOnlyNote(l)
	}
	if hostedHeadlessly(l) {
		return "Stored in the mailbox. " + e.headlessMessage(l)
	}
	if note, remote := e.remotePullOnlyNote(l); remote {
		return note
	}
	if note := e.unavailableBindingSendNote(l); note != "" {
		return note
	}
	if e.antigravityBinding(l) != 0 && !e.socketOwnsDelivery(l) {
		return e.antigravityWakeNote(l, m)
	}
	return e.socketOrCommandDeliveryNote(l, m)
}

func (e *Engine) socketOrCommandDeliveryNote(l *core.Agent, m *core.Message) string {
	socket, self := e.sendNoteSocketRoute(l)
	command := e.localCommandConfigured(wakeHarness(l)) && threadIDOf(l) != ""
	if !socket && !command {
		if alert, ok := e.closedClaudeBinding(l); ok {
			return e.closedClaudeSendNote(l, m, alert)
		}
		return e.PullOnlyNote(l)
	}
	if note := e.sendWakeCauseNote(l, m); note != "" {
		return note
	}
	if !socket {
		return e.PullOnlyNote(l)
	}
	return e.socketWakeNote(l, m, self)
}

func (e *Engine) socketWakeNote(l *core.Agent, m *core.Message, self bool) string {
	why := "its session socket is the selected delivery route"
	if self {
		why = "its in-session bridge owns the socket route"
	}
	if e.socketWritten["mail:"+noticeKey(l.ID, m.Serial)] {
		return "delivered to " + l.ID + "'s mailbox; " + why + "; a best-effort notice was already written " +
			"for this message, so no additional socket frame was sent. This mail remains " +
			"available at Stop or its next activation; the earlier write confirms no receiver acceptance."
	}
	return e.bestEffortSocketNote(l, wakeHarness(l), string(l.Status), why)
}

func (e *Engine) sendWakeCauseNote(l *core.Agent, m *core.Message) string {
	if m.Type == core.MsgNotify && (m.Consumed || e.messagePresented(l.ID, m)) {
		return "delivered to " + l.ID + "'s mailbox; this notify was already presented, so " +
			"no new wake was sent. read_mail retains recently consumed FYIs under the normal retention bounds."
	}
	if core.ClassifyWake("message.sent", m, false) == core.WakePassive {
		return "Delivered to " + l.ID + "'s mailbox. Low-priority notifications wait for the recipient's next activation."
	}
	if !e.socketActionableMessage(m) {
		return "delivered to " + l.ID + "'s mailbox; the operator's wake policy suppresses this wake: " +
			"it arrives at " + l.ID + "'s next activation (check_in, inbox, SessionStart " +
			"or its next actionable delivery)."
	}
	return ""
}

// A claiming bridge has its own socket evidence. Consult daemon discovery
// only when no bridge owns this mailbox, preserving the one-writer route.
func (e *Engine) sendNoteSocketRoute(l *core.Agent) (socket, bridge bool) {
	bridge, _ = e.SelfWaking(l.ID)
	return bridge || e.mightReachOverSocket(l), bridge
}

func (e *Engine) bestEffortSocketNote(l *core.Agent, named, state, why string) string {
	lead := why + ", but a session socket for it is open, so a best-effort notice will be tried."
	if harnessenv.NeedsNoWakeCommand(named) {
		lead = why + ", and one is open for it, so a best-effort notice is being handed to it now."
	}
	destination := "delivered to " + l.ID + ", which is " + state + "."
	if harnessenv.NeedsNoWakeCommand(named) || surfaceOf(l) == harnessenv.ClaudeDesktop {
		destination = "delivered to " + l.ID + e.claudeBetweenTurns(l) + "."
	}
	// The receipt caveat stays, the explanation of WHY moved to dibs://skills:
	// three sentences on every send were read once and skimmed for ever after
	// (claude-k7-ui-dev and brooklyn-desk, fleet survey 2026-10-18).
	return destination + " " + lead + " Nothing can confirm it arrived: " +
		"if its session holds peer messages, it arrives at that agent's next inbox or check_in."
}

func (e *Engine) claudeBetweenTurns(l *core.Agent) string {
	if e.socketLifecycle(l, time.Now()) == "idle" && e.currentClaudeMailHook(l) != "SessionEnd" {
		return ", which is between turns"
	}
	return ""
}

func (e *Engine) currentClaudeMailHook(l *core.Agent) string {
	session := l.CurrentSession
	if session == "" {
		session = l.SessionID
	}
	return e.children[e.childKey(e.HostID(), session)].mailHook
}

func (e *Engine) claudeHookSendNote(l *core.Agent) string {
	if surfaceOf(l) != harnessenv.ClaudeDesktop || !e.ownsHost(l) {
		return ""
	}
	if l.Status == core.StatusArchived {
		return "Stored in the mailbox for " + l.ID + ". " +
			"The archived agent must register again with the same nonce to read its mail."
	}
	switch e.currentClaudeMailHook(l) {
	case "Stop", "SessionStart":
		return "Stored in the mailbox for " + l.ID + e.claudeBetweenTurns(l) +
			". Mail is available at its next Stop or SessionStart hook. A new turn is unconfirmed."
	default:
		return ""
	}
}

func sleepingPullOnlyNote(l *core.Agent, named string, configured bool) string {
	why := "nothing on this board can wake " + named
	if configured {
		why = named + " has a wake command, but " + l.ID + " has never supplied " +
			"a harness thread id for it to resume"
	}
	return "delivered to " + l.ID + ", which is " + string(l.Status) + ", and " +
		why + ". Nothing will start it: this is NOT a message that will be seen " +
		"when it next wakes, because nothing is going to wake it. It waits until " +
		"a person starts that agent again. The message is not lost, and any " +
		"deadline on it will expire unread."
}
