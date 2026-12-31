// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// Keep the frozen v3 audit intact. Canonicalizing collections must not cause
// the new v4 projection to forget any other custody/content input either.
func TestRecoveryV4PreservesEveryOtherMessageField(t *testing.T) {
	for _, proposer := range []string{"survivor", "lead"} {
		for _, field := range reflect.VisibleFields(reflect.TypeFor[Message]()) {
			t.Run(proposer+"/"+field.Name, func(t *testing.T) {
				s := recoveryState()
				m := &Message{Serial: 10, From: "peer", To: "source", Type: MsgQuestion, State: MsgStatePending}
				s.Messages[10] = m
				r := &RecoveryRequest{From: "source", Into: "survivor", Fence: "v4:sha256:" + strings.Repeat("a", 64)}
				before := s.RecoveryFence(r, proposer, 0)
				if !strings.HasPrefix(before, "v4:sha256:") {
					t.Fatal("recorded prefix did not select canonical v4")
				}
				reflect.ValueOf(m).Elem().FieldByIndex(field.Index).Set(recoveryFieldValue(field.Type))
				stored, err := json.Marshal(m)
				if err != nil {
					t.Fatal(err)
				}
				after := s.RecoveryFence(r, proposer, 0)
				// Delivery bookkeeping, not custody or content: offering a relay
				// must not invalidate a recovery the person is looking at.
				unchanged := field.Name == "ContactEscalatedAt" || field.Name == "StallNotifiedDeclaration" ||
					field.Name == "ClaudeRelayOffered"
				if (before == after) != unchanged {
					t.Fatalf("field %s: equal=%v want=%v", field.Name, before == after, unchanged)
				}
				actual, err := json.Marshal(m)
				if err != nil || string(actual) != string(stored) {
					t.Fatal("canonical preview mutated stored mail", err)
				}
			})
		}
	}
}
