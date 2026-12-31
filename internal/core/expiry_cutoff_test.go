// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"encoding/json"
	"testing"
	"time"
)

func TestSweepRecordedExpiryCutoffPreservesAnUnelapsedDeadline(t *testing.T) {
	opened := time.Date(2026, 12, 30, 18, 8, 42, 0, time.UTC)
	state := NewState("clock-fixture", DefaultLimits())
	for _, op := range []*Op{
		{Kind: OpRegister, Name: "sender", NewToken: "cutoff-sender-token"},
		{Kind: OpRegister, Name: "recipient", NewToken: "cutoff-recipient-token"},
		{Kind: OpSendMessage, AgentID: "sender", To: "recipient", MsgType: MsgQuestion, Body: "clock-cutoff question"},
	} {
		if _, _, err := state.Apply(op, opened); err != nil {
			t.Fatal(err)
		}
	}
	serial := state.Serial
	var sweep Op
	if err := json.Unmarshal([]byte(`{"op":"sweep","expiry_cutoff":"2026-12-30T18:09:42Z"}`), &sweep); err != nil {
		t.Fatal(err)
	}
	sweep.Kind = OpSweep
	utc := opened.Add(42 * time.Minute)
	if _, _, err := state.Apply(&sweep, utc); err != nil {
		t.Fatal(err)
	}
	if state.Messages[serial].State != MsgStatePending {
		t.Fatal("UTC correction expired a question before its recorded expiry cutoff reached the deadline")
	}
	if _, events, err := state.Apply(&Op{Kind: OpSweep}, utc.Add(time.Second)); err != nil || len(events) == 0 {
		t.Fatalf("a historical sweep using its operation time did not expire the question: %v", err)
	}
}
