// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// TestJoinedHostSeatAdoptsItsHubSeatWithCoordinatorApproval is the migration
// path off the hub machine. An agent cannot carry its nonce to a joined host:
// a joined host may not act for an identity recorded on another host, so the
// nonce is refused there (TestHostCredentialHTTPSAdmissionAndLiveWakeRevocation).
// It registers a new seat on its new host and ASKS to adopt the old one. The
// ask carries no authority; the coordinator's approve on the hub does, and a
// joined host still cannot issue that approve (hostResponseGrantsAuthority).
// Before this was allowed, prepareJoinedHostTool refused every adopt from
// [join], so an agent that moved machines lost its mailbox.
func TestJoinedHostSeatAdoptsItsHubSeatWithCoordinatorApproval(t *testing.T) {
	f := newCloudFixture(t)
	admin := map[string]string{"X-Dibs-Local": "board-secret", "X-Dibs-Admin": "operator-proof"}

	old := f.tool(false, "register", map[string]any{"name": "migrating-seat", "nonce": "nonce-migrating-old"})
	oldToken, _ := old["token"].(string)
	oldID, _ := old["agent_id"].(string)
	coord := f.tool(false, "register", map[string]any{"name": "hub-coordinator", "nonce": "nonce-hub-coord", "session_id": "hub-coordinator-thread"})
	coordToken, _ := coord["token"].(string)
	sender := f.tool(false, "register", map[string]any{"name": "mail-sender", "nonce": "nonce-mail-sender"})
	senderToken, _ := sender["token"].(string)
	if oldID == "" || coordToken == "" || senderToken == "" {
		t.Fatalf("setup: hub registrations failed: %v", old)
	}
	if code, body := f.post(f.private, "/api/admin/role", admin,
		map[string]any{"agent": coord["agent_id"], "role": "coordinator"}); code != http.StatusOK {
		t.Fatalf("setup: coordinator grant refused: HTTP %d %v", code, body)
	}
	sent := f.tool(false, "send", map[string]any{
		"token": senderToken, "to": oldID, "type": "notify", "body": "mail waiting before the move",
	})
	if sent["ok"] != true {
		t.Fatalf("setup: mail to the old seat was refused: %v", sent)
	}

	// The old thread stops before the move, as the migration procedure says.
	if out := f.tool(false, "sign_off", map[string]any{"token": oldToken}); out["ok"] != true {
		t.Fatalf("setup: the old seat could not sign off: %v", out)
	}

	status, data := f.post(f.private, "/api/admin/host-credentials", admin,
		map[string]string{"action": "add", "host_id": "test-host-mini", "label": "mini"})
	credential, _ := data["credential"].(string)
	if status != http.StatusOK || credential == "" {
		t.Fatalf("setup: host enrollment did not issue a credential: HTTP %d", status)
	}
	hostCall := func(name string, args map[string]any) map[string]any {
		t.Helper()
		status, data := f.post(f.private, "/mcp",
			map[string]string{"X-Dibs-Host-Credential": credential, "MCP-Protocol-Version": "2026-07-28"},
			map[string]any{
				"jsonrpc": "2.0", "id": 1, "method": "tools/call",
				"params": map[string]any{"name": name, "arguments": args},
			})
		if status != http.StatusOK {
			t.Fatalf("%s: HTTP %d %v", name, status, data)
		}
		return data
	}
	moved := hostCall("register", map[string]any{"name": "migrating-seat-mini", "nonce": "nonce-migrating-new", "session_id": "mini-thread-1"})
	newToken := extractHostTestToken(t, moved)

	ask := hostCall("send", map[string]any{
		"token": newToken, "to": "coordinator", "type": "request",
		"body": "moved to mini; adopt my hub seat", "adopt": oldID,
	})
	if hostToolFailed(ask) {
		t.Fatalf("a joined host could not ask to adopt its hub seat: %v", ask)
	}
	serial := hostResultNumber(t, ask, "msg_serial")

	// The joined host cannot grant itself the adoption it asked for.
	self := hostCall("respond", map[string]any{"token": newToken, "msg_serial": serial, "disposition": "approve"})
	if !hostToolFailed(self) {
		t.Fatal("a joined host approved an adoption request")
	}

	approved := f.tool(false, "respond", map[string]any{"token": coordToken, "msg_serial": serial, "disposition": "approve"})
	if approved["ok"] != true {
		t.Fatalf("coordinator approval of the adoption was refused: %v", approved)
	}
	inbox := hostCall("inbox", map[string]any{"token": newToken})
	raw, _ := json.Marshal(inbox)
	if !strings.Contains(string(raw), "mail waiting before the move") {
		t.Fatalf("the adopted seat's mail did not reach the seat on the joined host: %s", raw)
	}

	// Authority-carrying shapes other than an adoption ask stay refused.
	for _, args := range []map[string]any{
		{"token": newToken, "to": "human", "type": "request", "body": "x", "grant": "coordinator"},
		{"token": newToken, "to": "coordinator", "type": "notify", "body": "x", "adopt": oldID},
	} {
		if !hostToolFailed(hostCall("send", args)) {
			t.Fatalf("a joined host sent an authority-carrying message: %v", args)
		}
	}
	if !hostToolFailed(hostCall("register", map[string]any{"name": "x", "recover_from": oldID})) {
		t.Fatal("a joined host used recover_from")
	}
}

func hostResultNumber(t *testing.T, data map[string]any, key string) float64 {
	t.Helper()
	result, _ := data["result"].(map[string]any)
	structured, _ := result["structuredContent"].(map[string]any)
	if structured == nil {
		content, _ := result["content"].([]any)
		if len(content) != 0 {
			block, _ := content[0].(map[string]any)
			text, _ := block["text"].(string)
			_ = json.Unmarshal([]byte(text), &structured)
		}
	}
	n, _ := structured[key].(float64)
	if n == 0 {
		t.Fatalf("no %s in %v", key, data)
	}
	return n
}
