// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "testing"

func TestAttachmentBoundsConstrainIngressNotHistory(t *testing.T) {
	for _, bound := range []string{"count", "path", "hash"} {
		t.Run(bound, func(t *testing.T) {
			s := NewState("attachments", DefaultLimits())
			ackReg(t, s, "sender", "sender", t0)
			ackReg(t, s, "recipient", "recipient", t0)
			op := &Op{
				Kind: OpSendMessage, Token: "sender", To: "recipient", MsgType: MsgNotify, Body: "files",
				Attachments: []Attachment{{Path: "/long/path", Hash: "long-hash"}, {Path: "/second"}},
			}
			if err := s.Admit(op); err != nil {
				t.Fatalf("high-limit setup: %v", err)
			}
			switch bound {
			case "count":
				s.Limits.MaxAttachments = 1
			case "path":
				s.Limits.MaxPathBytes = 1
			case "hash":
				s.Limits.MaxFilerefHash = 1
			}
			before := s.Serial
			if err := s.Admit(op); err == nil || s.Serial != before {
				t.Error("lowered attachment bound failed to refuse ingress without mutation", err)
			}
			if _, _, err := s.Apply(op, t0); err != nil {
				t.Fatal("historical attachment metadata refused", err)
			}
			if s.Serial != before+1 {
				t.Fatal("historical attachment send did not advance once")
			}
		})
	}
}
