// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"fmt"
	"testing"
)

func TestSendSupersedesClosesOnlyTheSendersPriorAsks(t *testing.T) {
	srv, _, _ := newServerWithEngine(t)
	tokens := map[string]any{}
	for _, name := range []string{"lead", "worker", "peer"} {
		r := toolCall(t, srv, "register", map[string]any{"name": name, "nonce": "fixture-" + name})
		tokens[name] = r["token"]
		toolCall(t, srv, "check_in", map[string]any{"token": tokens[name]})
	}
	send := func(from, to, kind, body string) any {
		t.Helper()
		r := toolCall(t, srv, "send", map[string]any{"token": tokens[from], "to": to, "type": kind, "body": body})
		if r["msg_serial"] == nil {
			t.Fatalf("setup send: %v", r)
		}
		return r["msg_serial"]
	}
	approved := send("lead", "worker", "request", "old work")
	if r := toolCall(t, srv, "respond", map[string]any{
		"token": tokens["worker"], "msg_serial": approved, "disposition": "approve",
	}); r["state"] != "approved" {
		t.Fatalf("setup approval: %v", r)
	}
	question := send("lead", "worker", "question", "old question")
	otherSender := send("peer", "worker", "question", "someone else's question")
	wrongRecipient := send("lead", "peer", "question", "wrong recipient")
	state := func(serial any) map[string]any {
		t.Helper()
		r := toolCall(t, srv, "read_mail", map[string]any{
			"token": tokens["worker"], "msg_serial": serial, "include_body": true,
		})
		m, ok := r["message"].(map[string]any)
		if !ok {
			t.Fatalf("read envelope %v: %v", serial, r)
		}
		return m
	}
	replace := func(ids ...any) map[string]any {
		t.Helper()
		return toolCall(t, srv, "send", map[string]any{
			"token": tokens["lead"], "to": "worker", "type": "request", "body": "replacement",
			"supersedes": ids, "op_id": "one-replacement",
		})
	}
	for _, bad := range []any{otherSender, wrongRecipient} {
		if r := replace(approved, bad); r["msg_serial"] != nil {
			t.Fatalf("ineligible list replaced an ask or sent a new one: %v", r)
		}
		if m := state(approved); m["state"] != "approved" {
			t.Fatalf("failed send withdrew valid prior work: %v", m)
		}
	}
	sent := replace(question, approved)
	if sent["msg_serial"] == nil {
		t.Fatalf("valid atomic replacement refused: %v", sent)
	}
	for _, serial := range []any{approved, question} {
		m := state(serial)
		if m["state"] != "withdrawn" || fmt.Sprint(m["superseded_by"]) != fmt.Sprint(sent["msg_serial"]) {
			t.Fatalf("old ask lost its replacement receipt: %v", m)
		}
	}
	if retry := replace(approved, question); retry["deduplicated"] != true || retry["msg_serial"] != sent["msg_serial"] {
		t.Fatalf("the same set did not deduplicate: %v", retry)
	}
	if conflict := replace(approved); conflict["code"] != "E_OP_ID_CONFLICT" {
		t.Fatalf("the supersession list was not bound to the send receipt: %v", conflict)
	}
}
