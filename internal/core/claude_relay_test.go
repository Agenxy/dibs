// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"errors"
	"testing"
)

const claudeRelayFoldThread = "df9a0959-95d5-4e31-ad03-3fbb6cbbc66a"

func claudeRelayFoldFixture(t *testing.T, limits Limits) (*State, Op) {
	t.Helper()
	s := NewState("claude-relay", limits)
	for _, op := range []Op{
		{Kind: OpRegister, Name: "sender", NewToken: "sender-token"},
		{Kind: OpRegister, Name: "dibs", NewToken: "dibs-token", Nonce: DibsNonce, HumanMint: true},
		{
			Kind: OpRegister, Name: "target", NewToken: "target-token", SessionID: claudeRelayFoldThread,
			Agent: &AgentInfo{Surface: "claude-desktop"},
		},
		{
			Kind: OpRegister, Name: "relay", NewToken: "relay-token",
			Agent: &AgentInfo{Surface: "claude-desktop", ClaudeRelay: ClaudeRelayEnabled},
		},
	} {
		if err := s.Admit(&op); err != nil {
			t.Fatalf("setup register %s: %v", op.Name, err)
		}
		mustApply(t, s, &op, t0)
		mustApply(t, s, &Op{Kind: OpAckBoard, Token: op.NewToken}, t0)
	}
	res := mustApply(t, s, &Op{
		Kind: OpSendMessage, Token: "sender-token", To: "target", MsgType: MsgQuestion, Body: "private request",
	}, t0)
	m := s.Messages[res["msg_serial"].(uint64)]
	return s, Op{
		Kind: OpClaudeRelayNotified, Token: "dibs-token", To: "relay", MsgSerial: m.Serial,
		SessionID: "local_target", SessionAlias: claudeRelayFoldThread,
		MsgType: MsgNotify, Body: ClaudeRelayNotice(m),
	}
}

func TestClaudeRelayNoticeAdmissionAndFold(t *testing.T) {
	s, op := claudeRelayFoldFixture(t, DefaultLimits())
	for _, tc := range []struct {
		name string
		edit func(*Op)
	}{
		{"ordinary actor", func(op *Op) { op.Token = "sender-token" }},
		{"original sender", func(op *Op) { op.To = "sender" }},
		{"original target", func(op *Op) { op.To = "target" }},
		{"original body", func(op *Op) { op.Body = "private request" }},
		{"wrong app session shape", func(op *Op) { op.SessionID = "https://example.invalid" }},
		{"wrong target thread", func(op *Op) { op.SessionAlias = "29d45540-deec-4a10-b7af-7df6f16d5d20" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := op
			tc.edit(&bad)
			if err := s.Admit(&bad); err == nil {
				t.Fatal("invalid relay notice was admitted")
			}
		})
	}
	if err := s.Admit(&op); err != nil {
		t.Fatal(err)
	}
	before := s.Serial
	mustApply(t, s, &op, t0)
	target := s.Agents["target"]
	episode := s.ActiveClaudeRelay(target)
	if s.Serial != before+1 || episode == nil || episode.NoticeSerial != s.Serial {
		t.Fatalf("notice and episode did not advance together: %+v", episode)
	}
	notice := s.Messages[episode.NoticeSerial]
	if notice.Body != op.Body || notice.ClaudeRelaySession != op.SessionID || notice.To != "relay" ||
		ClassifyWake("message.sent", notice, false) != WakeActionRequired {
		t.Fatalf("relay did not get an actionable factual notify: %+v", notice)
	}
	if err := s.Admit(&op); err == nil {
		t.Fatal("a second notice was admitted for the same episode")
	}
	close := &Op{Kind: OpClaudeRelayResolved, AgentID: target.ID, ContactSerial: episode.NoticeSerial + 1}
	if err := s.Admit(close); err == nil {
		t.Fatal("a different notice serial passed closure admission")
	}
	close.ContactSerial = episode.NoticeSerial
	if err := s.Admit(close); err != nil {
		t.Fatal(err)
	}
	mustApply(t, s, close, t0)
	before = s.Serial
	mustApply(t, s, close, t0)
	if s.Serial != before || s.ActiveClaudeRelay(target) != nil || !episode.Resolved {
		t.Fatal("repeat turn evidence reopened or rewrote the closed episode")
	}
}

func TestClaudeRelaySettingAdmissionAndFullMailbox(t *testing.T) {
	limits := DefaultLimits()
	limits.MaxMailboxDepth = 1
	s, notice := claudeRelayFoldFixture(t, limits)
	edit := &Op{Kind: OpUpdate, Token: "sender-token", Agent: &AgentInfo{ClaudeRelay: ClaudeRelayEnabled}}
	if err := s.Admit(edit); err == nil {
		t.Fatal("non-desktop agent was able to opt in")
	}
	edit.Token = "relay-token"
	if err := s.Admit(edit); err != nil {
		t.Fatal("opt-in lost the current desktop surface:", err)
	}
	edit.Agent.ClaudeRelay = ClaudeRelayDisabled
	if err := s.Admit(edit); err != nil {
		t.Fatal("opt-out was refused:", err)
	}
	mustApply(t, s, edit, t0)
	if err := s.Admit(&notice); err == nil {
		t.Fatal("notice was admitted for a seat that opted out")
	}
	edit.Agent.ClaudeRelay = ClaudeRelayEnabled
	mustApply(t, s, edit, t0)
	mustApply(t, s, &Op{
		Kind: OpSendMessage, Token: "sender-token", To: "relay", MsgType: MsgRequest, Body: "fills relay mailbox",
	}, t0)
	before := s.Serial
	if err := admitAndApply(s, &notice, t0); !errors.Is(err, ErrMailboxFull) {
		t.Fatalf("full relay mailbox: %v", err)
	}
	if s.Serial != before || s.Agents["target"].ClaudeRelay != nil {
		t.Fatal("failed send recorded a relay episode")
	}
	notice.MsgSerial = 0
	if _, _, err := s.Apply(&notice, t0); err == nil {
		t.Fatal("notice with a missing source applied")
	}
}
