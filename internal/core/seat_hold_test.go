// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"testing"
	"time"
)

func TestSeatHoldFenceOnlyForChangedRegisterOnLegacySeat(t *testing.T) {
	now := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	state := NewState("board", DefaultLimits())
	legacy := &Op{Kind: OpRegister, Name: "worker", Nonce: "fixture-nonce", NewToken: "fixture-token"}
	if _, _, err := state.Apply(legacy, now); err != nil {
		t.Fatal(err)
	}
	retry := *legacy
	retry.V7Semantics, retry.RecordSeatHold = true, true
	retry.NewToken = "replacement-fixture-token"
	if state.NeedsSeatHoldFence(&retry, now) {
		t.Fatal("identical retry must not install the seat reader fence")
	}
	if _, _, err := state.Apply(&retry, now); err != nil || state.Serial != 1 || state.Agents["worker"].SeatHold != nil {
		t.Fatalf("retry unexpectedly opened its seat: %v", err)
	}
	retry.SessionID = "new-fixture-session"
	if !state.NeedsSeatHoldFence(&retry, now) {
		t.Fatal("the first changed live register needs the reader fence")
	}
	if _, _, err := state.Apply(&retry, now); err != nil {
		t.Fatal(err)
	}
	hold := state.Agents["worker"].SeatHold
	if hold == nil || hold.Method != "resume" || hold.Generation != 1 || hold.Serial != 2 {
		t.Fatalf("legacy seat did not get its first known opening: %+v", hold)
	}
}
