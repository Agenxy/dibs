// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"strings"
	"testing"
)

func TestOldBridgeCannotSuppressDeliveryForAnUnheldSession(t *testing.T) {
	srv, eng, _ := newServerWithEngine(t)
	sender := toolCall(t, srv, "register", map[string]any{"name": "sender"})
	seat := toolCall(t, srv, "register", map[string]any{
		"name": "secondary", "session_id": "claude-child:fixture-logical-session", "harness": "Claude Code",
	})
	id, _ := seat["agent_id"].(string)
	token, _ := seat["token"].(string)
	if id == "" || token == "" {
		t.Fatal("setup: no secondary mailbox")
	}
	stream := listenDeclaringSelfWake(t, srv, token, "01a10520-0000-7000-8000-000000000010")
	if !awaitAck(stream) {
		t.Fatal("setup: old-style subscription was not acknowledged")
	}
	if live, _ := eng.SelfWaking(id); live {
		t.Fatal("an unheld session's old bridge claim suppressed daemon delivery")
	}
	res := toolCall(t, srv, "send", map[string]any{
		"token": sender["token"], "to": id, "type": "question", "body": "unreachable-mailbox-marker",
	})
	note, _ := res["note"].(string)
	for _, promise := range []string{"bridge owns the socket", "one is open", "notice will be tried", "being handed to it now"} {
		if strings.Contains(note, promise) {
			t.Fatalf("receipt promised an unbound route: %s", note)
		}
	}
}
