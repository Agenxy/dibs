// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "testing"

func TestClassifyWake(t *testing.T) {
	cases := []struct {
		event    string
		mail     *Message
		required bool
		want     WakeCause
	}{
		{"message.sent", &Message{Type: MsgNotify}, false, WakeNormal},
		{"message.sent", &Message{Type: MsgNotify, RequestPriority: "low"}, false, WakePassive},
		{"message.sent", &Message{Type: MsgNotify, RequestPriority: "high"}, false, WakeNormal},
		{"message.sent", &Message{Type: MsgQuestion}, false, WakeActionRequired},
		{"message.sent", &Message{Type: MsgRequest, RequestPriority: "low"}, false, WakeActionRequired},
		{"message.sent", &Message{Type: MsgHandoff}, false, WakeActionRequired},
		{"message.adopted", &Message{Type: MsgQuestion}, false, WakeActionRequired},
		{"message.adopted", &Message{Type: MsgNotify, RequestPriority: "low"}, false, WakePassive},
		{"message.answered", nil, false, WakeActionRequired},
		{"message.approved", &Message{Type: MsgRequest}, true, WakePassive},
		{"message.approved", &Message{Type: MsgRequest, Grant: "member"}, false, WakeActionRequired},
		{"message.denied", nil, false, WakeActionRequired},
		{"message.declined", nil, false, WakeActionRequired},
		{"message.done", nil, false, WakeActionRequired},
		{"message." + MsgStateExpiredSilent, nil, false, WakeActionRequired},
		{"message." + MsgStateExpiredDormant, nil, false, WakeActionRequired},
		{"message." + MsgStateExpiredDead, nil, false, WakeActionRequired},
		{"message.withdrawn", nil, false, WakeActionRequired},
		{"message.progress", nil, true, WakePassive},
		{"message.queued", nil, true, WakePassive},
		{"message.queue_changed", nil, true, WakePassive},
		{"wake.outcome", nil, true, WakePassive},
		{"wake.failed", nil, true, WakePassive},
		{"wake.usage_limit", nil, false, WakeNormal},
		{"wake.usage_limit", nil, true, WakeNormal},
		{"wake.nudge_outcome", nil, false, WakeNormal},
		{"wake.nudge_outcome", nil, true, WakeNormal},
		{"message.review", nil, false, WakePassive},
		{"message.review", nil, true, WakeActionRequired},
		{"agent.registered", nil, false, WakePassive},
	}
	for _, tc := range cases {
		if got := ClassifyWake(tc.event, tc.mail, tc.required); got != tc.want {
			t.Errorf("ClassifyWake(%q, %+v, %v) = %v, want %v", tc.event, tc.mail, tc.required, got, tc.want)
		}
	}
}
