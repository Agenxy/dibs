// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"slices"
	"testing"
)

func TestMergeApprovalFenceReportsChangedInputs(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(*State)
	}{
		{"identity", "identities", func(s *State) { s.Agents["survivor"].CurrentSession = "different-session" }},
		{"declaration", "declarations", func(s *State) { s.Agents["source"].Slots["s1"] = Slot{Text: "new work"} }},
		{"claim", "claims or space memberships", func(s *State) {
			s.Claims = append(s.Claims, &Claim{Agent: "source", Path: "/fixture/new", Host: "fixture-host"})
		}},
		{"queued work", "owed work or mail effects", func(s *State) {
			s.Messages[10].State, s.Messages[10].QueueDebt = MsgStateQueued, true
		}},
		{"approved work predating the queue", "owed work or mail effects", func(s *State) {
			s.Messages[10].State = MsgStateApproved
		}},
		{"outgoing rewrite to survivor", "owed work or mail effects", func(s *State) {
			s.Messages[11] = &Message{Serial: 11, From: "source", To: "survivor", Type: MsgNotify, State: MsgStatePending}
		}},
		{"credential mapping", "credentials", func(s *State) { s.Nonces["additional-nonce"] = "source" }},
		{"new ordinary request", "", func(s *State) {
			s.Messages[11] = &Message{Serial: 11, From: "lead", To: "source", Type: MsgRequest, State: MsgStatePending}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := recoveryState()
			s.Messages[10] = &Message{Serial: 10, From: "lead", To: "source", Type: MsgRequest, State: MsgStatePending}
			from, into := "source", "survivor"
			direct := s.MergeFence(from, into, 0)
			effect := &MergeRequest{From: from, Into: into, Fence: s.MergePreviewFence(from, into, direct)}
			tc.change(s)
			var want []string
			if tc.want != "" {
				want = []string{tc.want}
			}
			if changes := s.MergeApprovalChanges(effect, 0); !slices.Equal(changes, want) {
				t.Fatalf("approval change categories = %v, want %v", changes, want)
			}
			legacy := &MergeRequest{From: from, Into: into, Fence: direct}
			if changes := s.MergeApprovalChanges(legacy, 0); !slices.Equal(changes, []string{"inputs covered by the older preview"}) {
				t.Fatalf("legacy fence failed to guard its recorded inputs: %v", changes)
			}
		})
	}
}
