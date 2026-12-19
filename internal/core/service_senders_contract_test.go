// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

// Decode the proposed on-disk vocabulary through existing public types, so
// unchanged main can run this test and fail on behavior rather than compile.
func TestServiceSenderRecordedLifecycleReplaysWithoutAnAgentMailbox(t *testing.T) {
	operations := []string{
		`{"kind":"register","name":"admin","new_token":"fixture-admin"}`,
		`{"kind":"grant_role","to":"admin","mode":"admin"}`,
		`{"kind":"register","name":"receiver","new_token":"fixture-receiver"}`,
		`{"kind":"service_add","token":"fixture-admin","service_sender":{"id":"service-job","name":"job","recipients":["receiver"],"verifier":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}`,
		`{"kind":"service_notify","service_id":"service-job","to":"receiver","msg_type":"notify","body":"fixture evidence"}`,
		`{"kind":"service_revoke","token":"fixture-admin","service_id":"service-job"}`,
	}
	var expected []byte
	for _, phase := range []string{"initial fold", "replay"} {
		state := NewState("fixture", DefaultLimits())
		for i, raw := range operations {
			var op Op
			if err := json.Unmarshal([]byte(raw), &op); err != nil {
				t.Fatal(err)
			}
			before := state.Serial
			if _, _, err := state.Apply(&op, time.Unix(int64(i+1), 0)); err != nil {
				t.Fatalf("%s must fold recorded %s: %v", phase, op.Kind, err)
			}
			if state.Serial != before+1 {
				t.Fatalf("%s changed durable state without one serial advance", op.Kind)
			}
		}
		if state.Agents["service-job"] != nil || len(state.Agents) != 2 {
			t.Fatal("a service must not create an ordinary agent/session/mailbox lifecycle")
		}
		mail := state.Inbox("receiver")
		if len(mail) != 1 || mail[0].From != "service-job" || mail[0].Type != MsgNotify {
			t.Fatal("recorded notify did not retain the service sender provenance")
		}
		encoded, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		if phase == "initial fold" {
			expected = encoded
		} else if !reflect.DeepEqual(expected, encoded) {
			t.Fatal("replaying the same service records changed state")
		}
	}
}
