// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestCredentialRotationKeepsMailboxAndRevokesThePair(t *testing.T) {
	srv, _ := newServer(t)
	oldNonce := strings.Repeat("1", 64)
	target := toolCall(t, srv, "register", map[string]any{
		"name": "custody-fixture", "nonce": oldNonce, "session_id": "fixture-session",
	})
	sender := toolCall(t, srv, "register", map[string]any{"name": "sender-fixture"})
	id, token := target["agent_id"], target["token"]
	if id == nil || token == nil || sender["token"] == nil {
		t.Fatal("fixtures did not register")
	}
	oldListen := openListenFrom(t, srv, token.(string), "fixture-session", nil)
	toolCall(t, srv, "check_in", map[string]any{"token": sender["token"]})
	question := toolCall(t, srv, "send", map[string]any{
		"token": sender["token"], "to": id, "type": "question", "body": "mail survives rotation",
	})
	if question["msg_serial"] == nil {
		t.Fatal("fixture question was not stored")
	}
	if !awaitUpdate(oldListen, "dibs://inbox") {
		t.Fatal("the old stream never received the setup event")
	}
	nextToken, nextNonce := strings.Repeat("2", 64), strings.Repeat("3", 64)
	args := map[string]any{
		"agent_id": id, "token": token, "new_token": nextToken, "new_nonce": nextNonce,
		"expected_generation": 0, "session_id": "fixture-session",
	}
	foreign := rpc(t, srv, "2026-07-28", "dibs/credentials/rotate", map[string]any{
		"agent_id": id, "token": sender["token"], "new_token": nextToken, "new_nonce": nextNonce,
		"expected_generation": 0, "session_id": "fixture-session",
	})
	if foreign["result"] != nil {
		t.Fatal("a token rotated another mailbox")
	}
	rotation := rpc(t, srv, "2026-07-28", "dibs/credentials/rotate", args)
	result, _ := rotation["result"].(map[string]any)
	if result["credential_generation"] != float64(1) || result["agent_id"] != id {
		t.Fatal("the authorized rotation did not commit")
	}
	deadline := time.After(3 * time.Second)
awaitClose:
	for {
		select {
		case line, open := <-oldListen:
			if !open {
				break awaitClose
			}
			if strings.Contains(line, "notifications/resources/updated") {
				t.Fatal("retired stream received a notification after commit")
			}
		case <-deadline:
			t.Fatal("retired stream stayed open after commit")
		}
	}
	nextListen := openListenFrom(t, srv, nextToken, "fixture-session", float64(0))
	if !awaitUpdate(nextListen, "dibs://inbox") {
		t.Fatal("replacement stream did not recover the unread message")
	}
	encoded, err := json.Marshal(rotation)
	if err != nil || strings.Contains(string(encoded), nextToken) || strings.Contains(string(encoded), nextNonce) {
		t.Fatal("the rotation receipt exposed a credential")
	}
	if got := toolCall(t, srv, "inbox", map[string]any{"token": token}); got["code"] != "E_BAD_TOKEN" {
		t.Fatal("old token still opens the mailbox")
	}
	for _, tool := range []string{"register", "resume"} {
		a := map[string]any{"nonce": oldNonce}
		if tool == "register" {
			a["name"] = "custody-fixture"
		} else {
			a["resume_id"] = "old-recovery"
		}
		if got := toolCall(t, srv, tool, a); got["code"] != "E_NONCE_RETIRED" {
			t.Fatalf("%s accepted, or misdiagnosed, the retired nonce", tool)
		}
	}
	if got := toolCall(t, srv, "read_mail", map[string]any{
		"token": nextToken, "msg_serial": question["msg_serial"],
	}); got["message"] == nil {
		t.Fatal("the new credential could not read the original mailbox")
	}
	args["token"] = nextToken
	retry := rpc(t, srv, "2026-07-28", "dibs/credentials/rotate", args)
	receipt, _ := retry["result"].(map[string]any)
	if receipt["serial"] != result["serial"] || receipt["credential_generation"] != float64(1) {
		t.Fatal("reconciling the committed pair changed generation or serial")
	}
}
