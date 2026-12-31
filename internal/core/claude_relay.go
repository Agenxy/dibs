// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"fmt"
	"strings"
	"time"
)

// Relay operations and the stored states of a seat's opt-in.
const (
	OpClaudeRelayNotified = "claude_relay_notified"
	OpClaudeRelayResolved = "claude_relay_resolved"
	ClaudeRelayEnabled    = "enabled"
	ClaudeRelayDisabled   = "disabled"
)

// ClaudeRelayEpisode records one factual alert for a target's current binding.
// The latest episode survives the relay notice's normal FYI retention.
type ClaudeRelayEpisode struct {
	SourceSerial  uint64
	NoticeSerial  uint64
	RelayAgent    string
	RelayCreated  uint64
	TargetSession string
	HostID        string
	Resolved      bool
}

// ClaudeRelayNotice is the same factual text for either relay route.
func ClaudeRelayNotice(m *Message) string {
	return fmt.Sprintf("Dibs: new %s from %s, message #%d.", m.Type, m.From, m.Serial)
}

// ActiveClaudeRelay evaluates the durable episode against the current binding
// and source mail. Delivered mail closes it even if the request is still open.
func (s *State) ActiveClaudeRelay(target *Agent) *ClaudeRelayEpisode {
	if target.Retired() || target.Agent == nil || target.Agent.Surface != "claude-desktop" {
		return nil
	}
	episode := target.ClaudeRelay
	if episode == nil || episode.Resolved || !target.SessionIsCurrent(episode.TargetSession) {
		return nil
	}
	if episode.HostID != "" {
		relay := s.Agents[episode.RelayAgent]
		if target.Agent.HostID != episode.HostID || relay.Retired() ||
			relay.Agent == nil || relay.Agent.HostID != episode.HostID {
			return nil
		}
	}
	source := s.Messages[episode.SourceSerial]
	if !source.RelayableClaudeAsk() || source.To != target.ID {
		return nil
	}
	return episode
}

// RelayableClaudeAsk reports whether the original mail still needs a wake. It
// covers all mail that would otherwise alert the person: a kind missing here
// reaches them although a relay seat could have taken it.
func (m *Message) RelayableClaudeAsk() bool {
	return m != nil && m.State == MsgStatePending && !m.Consumed && m.ContactEligible()
}

func (s *State) admitClaudeRelay(op *Op) error {
	if err := s.admitClaudeRelaySetting(op); err != nil {
		return err
	}
	switch op.Kind {
	case OpClaudeRelayNotified:
		return s.admitClaudeRelayNotice(op)
	case OpClaudeRelayResolved:
		if target := s.Agents[op.AgentID]; target != nil {
			if episode := s.ActiveClaudeRelay(target); episode != nil && episode.NoticeSerial == op.ContactSerial {
				return nil
			}
		}
		return errf("E_BAD_CONTACT", "inspect the current relay episode", "Claude relay episode changed")
	}
	return nil
}

func (s *State) admitClaudeRelaySetting(op *Op) error {
	if op.Agent == nil || op.Agent.ClaudeRelay == "" {
		return nil
	}
	if op.Kind == OpRegister || op.Kind == OpUpdate {
		if op.Agent.ClaudeRelay == ClaudeRelayDisabled {
			return nil
		}
		surface := op.Agent.Surface
		if op.Kind == OpUpdate && surface == "" {
			if a := s.AgentByToken(op.Token); a != nil && a.Agent != nil {
				surface = a.Agent.Surface
			}
		}
		if surface == "claude-desktop" && op.Agent.ClaudeRelay == ClaudeRelayEnabled {
			return nil
		}
	}
	return errf("E_BAD_ARG", "register or update claude_relay from a verified Claude Desktop session",
		"invalid Claude relay opt-in")
}

func (s *State) admitClaudeRelayNotice(op *Op) error {
	actor := s.AgentByToken(op.Token)
	if actor == nil || actor.Nonce != DibsNonce {
		return errf("E_FORBIDDEN", "inspect daemon relay notices in your own inbox",
			"Claude relay notices are daemon-authored")
	}
	if m := s.Messages[op.MsgSerial]; claudeRelaySource(op, m) && s.claudeRelayBindingsMatch(op, m) {
		target := s.Agents[m.To]
		if target.ClaudeRelay == nil || target.ClaudeRelay.SourceSerial != m.Serial {
			return nil
		}
	}
	return errf("E_BAD_CONTACT", "inspect the unread ask, its Claude Desktop binding and the relay seat",
		"invalid Claude relay notice")
}

func claudeRelaySource(op *Op, m *Message) bool {
	return m.RelayableClaudeAsk() && !m.ClaudeRelayOffered && m.From != op.To && m.To != op.To && m.From != m.To &&
		strings.HasPrefix(op.SessionID, "local_") && len(op.SessionID) <= 70 &&
		op.MsgType == MsgNotify && op.Body == ClaudeRelayNotice(m)
}

func (s *State) claudeRelayBindingsMatch(op *Op, m *Message) bool {
	target, relay := s.Agents[m.To], s.Agents[op.To]
	return !target.Retired() && target.Agent != nil && target.Agent.Surface == "claude-desktop" &&
		LooksLikeThreadID(op.SessionAlias) && target.SessionIsCurrent(op.SessionAlias) &&
		s.ActiveClaudeRelay(target) == nil && !relay.Retired() && relay.Agent != nil &&
		relay.Agent.Surface == "claude-desktop" && relay.Agent.ClaudeRelay == ClaudeRelayEnabled &&
		(op.Agent == nil || op.Agent.HostID != "" &&
			target.Agent.HostID == op.Agent.HostID && relay.Agent.HostID == op.Agent.HostID)
}

func (s *State) applyClaudeRelayNotified(actor *Agent, op *Op, now time.Time) (Result, []Event, error) {
	source := s.Messages[op.MsgSerial]
	if source == nil || s.Agents[source.To] == nil {
		return nil, nil, errf("E_NO_MESSAGE", "inspect the original ask before relaying it", "Claude relay source is gone")
	}
	res, events, err := s.applySend(actor, &Op{
		To: op.To, MsgType: MsgNotify, Body: op.Body,
		Retention:       op.Retention,
		Fold:            op.Fold,
		MailboxCapacity: op.MailboxCapacity, MailboxUnreadOnly: op.MailboxUnreadOnly,
	}, now)
	if err != nil {
		return nil, nil, err
	}
	serial := res["msg_serial"].(uint64)
	s.Messages[serial].ClaudeRelaySession = op.SessionID
	if op.ContactOnce {
		source.ClaudeRelayOffered = true
	}
	target := s.Agents[source.To]
	target.ClaudeRelay = &ClaudeRelayEpisode{
		SourceSerial: source.Serial, NoticeSerial: serial, RelayAgent: op.To,
		RelayCreated: s.Agents[op.To].CreatedSerial, TargetSession: op.SessionAlias,
	}
	if op.Agent != nil {
		target.ClaudeRelay.HostID = op.Agent.HostID
	}
	return res, events, nil
}

func (s *State) applyClaudeRelayResolved(op *Op, now time.Time) (Result, []Event, error) {
	target := s.Agents[op.AgentID]
	if target == nil || target.ClaudeRelay == nil ||
		target.ClaudeRelay.NoticeSerial != op.ContactSerial || target.ClaudeRelay.Resolved {
		return Result{"ok": true}, nil, nil
	}
	target.ClaudeRelay.Resolved = true
	var events []Event
	s.finish(&events, now)
	return Result{"ok": true}, events, nil
}
