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

func TestSendSupersedesUsesResolvedRecipient(t *testing.T) {
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		for _, to := range []string{"human", "coordinator"} {
			t.Run(version+"/"+to, func(t *testing.T) {
				f := newSupportedMerge(t, version)
				sender := f.into["token"]
				toID := f.lead["agent_id"].(string)
				if to == "human" {
					id, _, err := f.e.HumanAgent(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					toID = id
				}
				old := f.call("send", map[string]any{
					"token": sender, "to": toID, "type": "question", "body": "old ask",
				})["msg_serial"]
				args := map[string]any{
					"token": sender, "to": to, "type": "question", "body": "revised ask",
					"supersedes": []any{old}, "op_id": "alias-retry",
				}
				assertAliasedSupersession(f, args, old, toID)
			})
		}
	}
}

func TestSendSupersedesRefreshesHumanMergeRequest(t *testing.T) {
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		t.Run(version, func(t *testing.T) {
			f := newSupportedMerge(t, version)
			human, _, err := f.e.HumanAgent(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			preview := func() map[string]any {
				p := f.call("merge_agents", f.args())
				return map[string]any{"from": f.source["agent_id"], "into": f.into["agent_id"], "fence": p["fence"]}
			}
			first := preview()
			args := map[string]any{
				"token": f.lead["token"], "to": "human", "type": "request", "body": "old merge approval",
				"merge": first,
			}
			old := f.call("send", args)["msg_serial"]
			args["body"], args["supersedes"], args["op_id"] = "refreshed merge approval", []any{old}, "refresh-merge"
			f.call("declare", map[string]any{"token": f.into["token"], "text": "changed approval scope"})
			// A direct id reaches the typed eligibility check even on the old code.
			args["to"] = human
			if stale := f.raw("send", args); stale["code"] != "E_MERGE_STALE" {
				t.Errorf("stale replacement should refuse with its own fence error: %v", stale)
			}
			args["merge"] = nil
			if ordinary := f.raw("send", args); ordinary["code"] != "E_BAD_DISPOSITION" {
				t.Fatalf("ordinary send superseded typed approval: %v", ordinary)
			}
			args["merge"] = map[string]any{"from": first["into"], "into": first["from"], "fence": first["fence"]}
			if different := f.raw("send", args); different["code"] != "E_BAD_DISPOSITION" {
				t.Fatalf("different pair superseded typed approval: %v", different)
			}
			args["to"], args["merge"] = "human", preview()
			replacement := assertAliasedSupersession(f, args, old, human)
			if err := f.e.AnswerNativeHuman(t.Context(), f.e.NodeID(), uint64(old.(float64)), "approve", "", ""); err == nil {
				t.Fatal("withdrawn approval still accepted a verdict")
			}
			serial := uint64(replacement.(float64))
			if err := f.e.AnswerNativeHuman(t.Context(), f.e.NodeID(), serial, "approve", "", ""); err != nil {
				t.Fatalf("fresh approval did not execute normally: %v", err)
			}
		})
	}
}

func assertAliasedSupersession(f *supportedMergeFixture, args map[string]any, old any, recipient string) any {
	f.t.Helper()
	replacement := f.call("send", args)["msg_serial"]
	oldMail := f.call("read_mail", map[string]any{
		"token": args["token"], "msg_serial": old, "include_body": true,
	})["message"].(map[string]any)
	if oldMail["state"] != "withdrawn" || oldMail["to"] != recipient || oldMail["superseded_by"] != replacement {
		f.t.Fatalf("prior ask did not withdraw with the same recipient and replacement receipt: %v", oldMail)
	}
	args["to"] = recipient
	if retry := f.call("send", args); retry["deduplicated"] != true || retry["msg_serial"] != replacement {
		f.t.Fatalf("retry with the canonical id did not deduplicate: %v", retry)
	}
	return replacement
}
