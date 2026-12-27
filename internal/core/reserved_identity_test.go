// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"strings"
	"testing"
)

func TestReservedIdentityCredentialsAreRejectedAtAdmission(t *testing.T) {
	state := NewState("reserved-admission", DefaultLimits())
	for _, nonce := range []string{"human:scratch-account", "system:scratch-account"} {
		for _, tc := range []struct {
			name string
			op   Op
		}{
			{"register", Op{Kind: OpRegister, Name: "scratch-agent", Nonce: nonce}},
			{"resume", Op{Kind: OpResume, Nonce: nonce, ResumeID: "scratch-resume"}},
			{"candidate recovery", Op{
				Kind: OpRegister, Name: "scratch-agent", RecoveryNonces: []string{"ordinary-fixture", nonce},
			}},
			{"minted input", Op{Kind: OpRegister, Name: "scratch-agent", MintedNonce: nonce}},
		} {
			t.Run(tc.name+"/"+nonce, func(t *testing.T) {
				requireBindingError(t, state.Admit(&tc.op), "E_NOT_PERMITTED")
			})
		}
	}
	if state.Serial != 0 || len(state.Agents) != 0 {
		t.Fatal("credential admission changed the board")
	}
	for _, op := range []Op{
		{Kind: OpRegister, Name: "ordinary", Nonce: "ordinary-fixture"},
		{Kind: OpRegister, Name: "reporter", Nonce: DibsNonce, HumanMint: true},
		{Kind: OpRegister, Name: "operator", Nonce: "human:scratch-account", HumanMint: true},
	} {
		if err := state.Admit(&op); err != nil {
			t.Fatalf("ordinary or trusted daemon registration was refused: %v", err)
		}
	}
}

func TestReservedRowsCannotBeAssignedToAnotherAgent(t *testing.T) {
	for _, nonce := range []string{"human:scratch-account", DibsNonce} {
		t.Run(nonce, func(t *testing.T) {
			state := NewState("reserved-effects", DefaultLimits())
			reserved := regPersistent(t, state, "reserved", "reserved-token", nonce, t0)
			worker := regPersistent(t, state, "worker", "worker-token", "worker-nonce", t0)
			before := state.Serial
			requireBindingError(t, state.Admit(&Op{
				Kind: OpBindSession, Token: reserved.Token, SessionID: "agent-session",
			}), "E_NOT_PERMITTED")

			// The nonce index alone preserves a retained archive's ownership.
			reserved.Nonce, reserved.Status = "", StatusArchived
			for _, op := range []Op{
				{Kind: OpAdoptAgent, To: reserved.ID, Token: worker.Token},
				{Kind: OpMergeAgents, To: reserved.ID, MergeInto: worker.ID},
				{Kind: OpMergeAgents, To: worker.ID, MergeInto: reserved.ID},
			} {
				requireBindingError(t, state.Admit(&op), "E_NOT_PERMITTED")
			}
			if state.Serial != before || !state.ReservedIdentityRow(reserved.ID) || state.ReservedIdentityRow(worker.ID) {
				t.Fatal("refusals changed mailbox ownership")
			}
		})
	}
}

func TestReservedTransfersCannotBeRequestedOrApproved(t *testing.T) {
	state, binding := humanBindingFixture(t)
	id := binding.HumanBinding.Row
	fence := "sha256:" + strings.Repeat("a", 64)
	merge := &MergeRequest{From: id, Into: "worker", Fence: fence}
	recovery := &RecoveryRequest{From: id, Into: "worker", Fence: fence}
	for _, op := range []Op{
		{Kind: OpSendMessage, To: id, MsgType: MsgRequest, Body: "preview only", Merge: merge},
		{Kind: OpSendMessage, To: id, MsgType: MsgRequest, Body: "preview only", Recovery: recovery},
	} {
		requireBindingError(t, state.Admit(&op), "E_NOT_PERMITTED")
	}
	for _, tc := range []struct {
		name   string
		effect Message
	}{
		{"adoption", Message{Adopt: id}},
		{"merge", Message{Merge: merge}},
		{"recovery", Message{Recovery: recovery}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A previously recorded request may still exist when policy changes.
			// Admission refuses its effect at the point of approval.
			serial := state.Serial + 1
			msg := tc.effect
			msg.Serial, msg.Type, msg.State = serial, MsgRequest, MsgStateDelivered
			state.Messages[serial] = &msg
			requireBindingError(t, state.Admit(&Op{
				Kind: OpRespond, MsgSerial: serial, Token: "original-token", Disposition: "approve",
			}), "E_NOT_PERMITTED")
			if state.Serial != serial-1 || msg.State != MsgStateDelivered {
				t.Fatal("refused approval advanced the journal or closed the envelope")
			}
		})
	}
}
