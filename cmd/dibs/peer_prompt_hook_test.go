// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/localtransport"
)

func TestVerifiedClaudePromptCreditsOnlyTheExactSocketText(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("verified Unix credentials")
	}
	for _, exact := range []bool{true, false} {
		name := "exact"
		if !exact {
			name = "quoted placard"
		}
		t.Run(name, func(t *testing.T) {
			f, lines := nativeMailboxFixture(t, true)
			seat := custodyFixtureCall(t, f, "register", map[string]any{"name": "peer-prompt-seat"})
			sender := f.direct(t, "register", map[string]any{"name": "peer-prompt-sender", "nonce": "synthetic-peer-prompt-sender"})
			id := seat["agent_id"].(string)
			waitRecoverySelfWake(t, f, id)
			mail := f.direct(t, "send", map[string]any{"token": sender["token"], "to": id, "type": "notify", "body": "peer-prompt-fyi"})
			assertCustodyCall(t, mail, true)
			wire := collect(lines, 2, 2*time.Second)
			if len(wire) != 2 {
				t.Fatalf("setup: got %d frames for offered socket notice", len(wire))
			}
			var frame struct{ Message struct{ Content string } }
			if err := json.Unmarshal([]byte(wire[1]), &frame); err != nil || !strings.Contains(frame.Message.Content, "peer-prompt-fyi") {
				t.Fatalf("setup: socket was missing the FYI: %v", err)
			}
			prompt := frame.Message.Content
			if !exact {
				prompt = "I quote this older notice:\n" + prompt
			}
			out := replacementFixtureHook(t, f, recoveryFixtureThread, "UserPromptSubmit", prompt)
			if exact && len(out) != 0 {
				t.Errorf("matching prompt added the same mail again: %v", out)
			}
			if !exact && !strings.Contains(string(marshalFixtureResult(t, out)), "read_mail(") {
				t.Errorf("a nonmatching prompt lost the passive reference: %v", out)
			}
			all, err := f.eng.AllMessages(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range all["messages"].([]*core.Message) {
				if item.Serial == uint64(mail["msg_serial"].(float64)) && item.Consumed {
					t.Fatal("socket text comparison consumed the retained FYI")
				}
			}
		})
	}
}
