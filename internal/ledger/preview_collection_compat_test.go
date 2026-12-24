// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// These were measured through the frozen v2/v3 encoders, not reconstructed
// by the test under review. The fixed fixture has mixed nil/[] choices.
const oldCollectionMergeFence = "merge:v2:sha256:921108240495a89b4e3ba5667947b7822ec6598714211bc790b728bb6dd02189/" +
	"6bf8a922ae44190baf19d0a66c902231baa620035063e7c5ce46f514bb4d2823" +
	"42dd3f04f76a71c78a176dd4968f0ddb0a59a108048aaa3841d8844fb5f6300b" +
	"3376152dd4790ef8cf454fd3f44049304b83d6b2010c50b8bb8aecca1bd657f1" +
	"be734dafc20a6ade633509214f537f4ccc103639094ccf572c7a1977c8b5b88509" +
	"3b3c3f0409626e48858ead519bcd6a0cbbafa69b6477e0a87ac69599f6ee9d"

const oldCollectionRecoveryFence = "v3:sha256:3bf2c1908a5efd970674b8e3b09649844567cbb971fc23a487058df6be78c74a"

func oldCollectionApprovalState() *core.State {
	s := core.NewState("recovery", core.DefaultLimits())
	s.Serial = 20
	s.Agents["source"] = &core.Agent{
		ID: "source", Name: "old-role", Kind: core.KindPersistent, Status: core.StatusDormant,
		CreatedSerial: 1, LastCoordination: time.Unix(1000, 0).UTC(), Slots: map[string]core.Slot{},
		Agent: &core.AgentInfo{HostID: "h", Harness: "Codex", Surface: "cli"},
	}
	s.Agents["survivor"] = &core.Agent{
		ID: "survivor", Name: "new-role", Kind: core.KindPersistent, Status: core.StatusActive,
		CreatedSerial: 2, LastCoordination: time.Unix(1060, 0).UTC(), Slots: map[string]core.Slot{},
		Agent:     &core.AgentInfo{HostID: "h", Harness: "Codex", Surface: "cli"},
		SessionID: "survivor-session", CurrentSession: "survivor-session",
	}
	s.Spaces["fixture"] = &core.Space{
		ID: "fixture", Owner: "source", Queue: []string{},
		Members: map[string]*core.Membership{"source": {Agent: "source", Evidence: []string{}, Score: 0.75}},
	}
	s.Messages[7] = &core.Message{
		Serial: 7, From: "lead", To: "human", Type: core.MsgRequest, State: core.MsgStatePending,
		Merge: &core.MergeRequest{From: "source", Into: "survivor", Fence: oldCollectionMergeFence},
	}
	s.Messages[8] = &core.Message{
		Serial: 8, From: "lead", To: "human", Type: core.MsgRequest, State: core.MsgStatePending,
		Recovery: &core.RecoveryRequest{From: "source", Into: "survivor", Fence: oldCollectionRecoveryFence},
	}
	return s
}

// Encrypted storage enters through the actual snapshot writer/reader. These
// checks exercise the production fence validators, not authority or liveness
// admission, which the engine's separate route tests retain.
func TestOldPreviewApprovalsKeepOnlyArrayEncodingAcrossEncryptedSnapshot(t *testing.T) {
	led, path := newLedger(t)
	live := oldCollectionApprovalState()
	check := func(s *core.State, tampered bool) {
		t.Helper()
		changes := s.MergeApprovalChanges(s.Messages[7].Merge, 7)
		if (len(changes) == 0) == tampered {
			t.Fatalf("old merge validator: tampered=%t changes=%v", tampered, changes)
		}
		if matched := s.MatchesCurrentRecoveryFence(s.Messages[8].Recovery, "survivor", 8); matched == tampered {
			t.Fatalf("old recovery validator: tampered=%t matched=%t", tampered, matched)
		}
	}
	check(live, false)
	snapshot := filepath.Join(filepath.Dir(path), SnapshotName)
	if err := writeSnapshot(snapshot, SnapshotHeader{Serial: live.Serial, Node: live.NodeID}, live, led.box); err != nil {
		t.Fatal(err)
	}
	_, restored, exists, err := readSnapshot(snapshot, led.box)
	if err != nil || !exists {
		t.Fatal("setup: actual encrypted snapshot", err)
	}
	if live.Spaces["fixture"].Queue == nil || live.Spaces["fixture"].Members["source"].Evidence == nil ||
		restored.Spaces["fixture"].Queue != nil || restored.Spaces["fixture"].Members["source"].Evidence != nil {
		t.Fatal("setup did not actually erase the chosen empty fields")
	}
	check(restored, false)
	restored.Spaces["fixture"].Members["source"].Score = 0.25
	check(restored, true)
}
